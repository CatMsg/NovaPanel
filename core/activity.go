package core

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"gorm.io/gorm"
)

// Activity summarizes one connection for a local authenticated account.
type Activity struct {
	ID          string    `json:"id"`
	User        string    `json:"user"`
	Source      string    `json:"source,omitempty"`
	Domain      string    `json:"domain,omitempty"`
	Destination string    `json:"destination,omitempty"`
	Protocol    string    `json:"protocol,omitempty"`
	Network     string    `json:"network"`
	Inbound     string    `json:"inbound"`
	Outbound    string    `json:"outbound"`
	StartedAt   time.Time `json:"startedAt"`
	EndedAt     time.Time `json:"endedAt"`
	Upload      uint64    `json:"upload"`
	Download    uint64    `json:"download"`
	Method      string    `json:"method,omitempty"`
	Target      string    `json:"target,omitempty"`
	Status      int       `json:"status,omitempty"`
	Media       string    `json:"media,omitempty"`
}
type activityOwner struct {
	id      uint
	stopped atomic.Bool
}
type activityProbe struct {
	mu       sync.Mutex
	owner    *activityOwner
	parser   *httpObserver
	first    uint32
	finished bool
	fields   Activity
}

var safeSegment = regexp.MustCompile(`^[a-zA-Z0-9._~-]{1,40}$`)
var safeLocale = regexp.MustCompile(`^[a-zA-Z]{2,3}([-_][a-zA-Z]{2})?$`)
var safeMedia = regexp.MustCompile(`^[a-zA-Z0-9.+-]+/[a-zA-Z0-9.+-]+$`)
var safeHost = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,253}$`)
var secretSegment = regexp.MustCompile(`(?i)^(?:auth|login|password|reset|token|session|sub|subscribe|key|oauth|invite|api[-_]?key)$`)
var httpMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "DELETE": true, "HEAD": true, "OPTIONS": true, "PATCH": true}

func activityTarget(raw string) string {
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.User != nil || len(raw) > 2048 || u.Scheme != "" && u.Scheme != "http" {
		return ""
	}
	parts := strings.Split(u.EscapedPath(), "/")
	hide := false
	for i, s := range parts {
		if s == "" {
			continue
		}
		if hide || !safeSegment.MatchString(s) || len(s) > 24 {
			parts[i] = "…"
		}
		hide = hide || secretSegment.MatchString(s)
	}
	path := strings.Join(parts, "/")
	// Keep only diagnostic parameters with restricted values. No free text,
	// credentials, complete headers, cookies or request/response bodies.
	q := url.Values{}
	for k, v := range u.Query() {
		if len(v) != 1 {
			continue
		}
		switch k {
		case "page", "limit", "offset", "size":
			if _, err := strconv.ParseUint(v[0], 10, 24); err == nil {
				q.Set(k, v[0])
			}
		case "lang", "locale":
			if safeLocale.MatchString(v[0]) {
				q.Set(k, v[0])
			}
		}
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	if len(path) > 512 {
		return ""
	}
	return path
}

// ReloadActivity preserves active probes for unchanged accounts.
func (c *ConnTracker) ReloadActivity() error {
	c.activityConfig.Lock()
	defer c.activityConfig.Unlock()
	var rows []struct {
		ID   uint
		Name string
	}
	if err := database.GetDB().Raw("SELECT id,name FROM clients WHERE name <> '' AND id > 0 AND id NOT IN (SELECT client_id FROM activity_disabled)").Scan(&rows).Error; err != nil {
		return err
	}
	next := make(map[string]*activityOwner, len(rows))
	c.access.Lock()
	defer c.access.Unlock()
	for _, r := range rows {
		if o := c.owners[r.Name]; o != nil && o.id == r.ID {
			next[r.Name] = o
		} else {
			next[r.Name] = &activityOwner{id: r.ID}
		}
	}
	for name, o := range c.owners {
		if next[name] != o {
			o.stopped.Store(true)
		}
	}
	c.owners = next
	return nil
}

func (c *ConnTracker) ConfigureActivity(id uint, enabled bool) error {
	c.activityConfig.Lock()
	defer c.activityConfig.Unlock()
	db := database.GetDB()
	var row struct{ Name string }
	if err := db.Table("clients").Select("name").Where("id=? AND name <> ''", id).Take(&row).Error; err != nil {
		return err
	}
	query := "INSERT OR IGNORE INTO activity_disabled(client_id) SELECT id FROM clients WHERE id=?"
	if enabled {
		query = "DELETE FROM activity_disabled WHERE client_id=?"
	}
	if err := db.Exec(query, id).Error; err != nil {
		return err
	}
	c.setActivity(id, row.Name, enabled)
	return nil
}

func (c *ConnTracker) setActivity(id uint, name string, on bool) {
	c.access.Lock()
	defer c.access.Unlock()
	if c.owners == nil {
		c.owners = map[string]*activityOwner{}
	}
	for key, owner := range c.owners {
		if owner.id == id || key == name {
			if on && owner.id == id && key == name {
				return
			}
			owner.stopped.Store(true)
			delete(c.owners, key)
		}
	}
	if on && id != 0 && name != "" {
		c.owners[name] = &activityOwner{id: id}
	}
}
func (c *ConnTracker) ActivityEnabled(id uint, name string) bool {
	c.access.Lock()
	defer c.access.Unlock()
	o := c.owners[name]
	return o != nil && o.id == id
}

type activityWrite struct {
	db    *gorm.DB
	owner uint
	entry Activity
}

var activityQueue = make(chan activityWrite, 1024)
var startActivityWorker sync.Once

func saveActivity(w activityWrite) {
	raw, err := json.Marshal(w.entry)
	if err == nil {
		w.db.Exec(`INSERT INTO network_activity(client_id,ended,payload)
 SELECT id,?,? FROM clients WHERE id=? AND name=?`, w.entry.EndedAt.Unix(), string(raw), w.owner, w.entry.User)
	}
}
func (c *ConnTracker) finishActivity(info *ConnectionInfo) {
	if info == nil || info.probe == nil || c.owners[info.User] != info.probe.owner {
		return
	}
	p := info.probe
	p.mu.Lock()
	e := p.fields
	p.mu.Unlock()
	e.ID, e.User, e.Source = info.ID, info.User, info.Source
	e.Network, e.Destination = info.Type, info.Destination
	if e.Protocol == "" {
		e.Protocol = info.Protocol
	}
	e.Inbound, e.Outbound = info.Inbound, info.Outbound
	e.StartedAt, e.EndedAt = info.StartedAt, time.Now()
	e.Upload, e.Download = info.Upload.Load(), info.Download.Load()
	if e.Method == "" {
		e.Status = 0
		e.Media = ""
	}
	if e.Domain == "" {
		e.Domain = info.Domain
	}
	db := database.GetDB()
	if db == nil {
		return
	}
	startActivityWorker.Do(func() {
		go func() {
			for w := range activityQueue {
				saveActivity(w)
			}
		}()
	})
	select {
	case activityQueue <- activityWrite{db, p.owner.id, e}:
	default:
		c.activityDrops.Add(1)
	}
}
