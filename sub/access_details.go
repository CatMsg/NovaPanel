package sub

import (
	"context"
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"time"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/service"
	mmdb "github.com/oschwald/maxminddb-golang/v2"
	"gorm.io/gorm"
)

type AccessEvent struct {
	Country        string `json:"-"`
	ID             int64  `json:"id"`
	At             int64  `json:"at"`
	App            string `json:"app"`
	Version        string `json:"version"`
	OS             string `json:"os"`
	IP             string `json:"ip"`
	Format         string `json:"format"`
	ViaCF          bool   `json:"viaCF" gorm:"column:via_cf"`
	IPChanged      bool   `json:"ipChanged"`
	VersionChanged bool   `json:"versionChanged"`
	OSChanged      bool   `json:"osChanged"`
	Geo            string `json:"geo" gorm:"-"`
}
type AccountActivity struct {
	Recording   bool           `json:"recording"`
	Up          int64          `json:"up"`
	Down        int64          `json:"down"`
	Connections int            `json:"connections"`
	Sources     map[string]int `json:"sources"`
}
type AccessDetails struct {
	AggregateTag string           `json:"aggregateTag,omitempty"`
	Auto         bool             `json:"auto"`
	Summary      []AccessSummary  `json:"summary"`
	Events       []AccessEvent    `json:"events"`
	Next         int64            `json:"next"`
	Activity     *AccountActivity `json:"activity,omitempty"`
	CityDB       bool             `json:"cityDB"`
	DBIP         bool             `json:"dbip"`
	ASNDB        bool             `json:"asnDB"`
}

func SubscriptionDetails(id uint, before int64) (AccessDetails, error) {
	return SubscriptionDetailsContext(context.Background(), id, before)
}
func SubscriptionDetailsContext(ctx context.Context, id uint, before int64) (AccessDetails, error) {
	var out AccessDetails
	rows, err := SubscriptionAccess(id)
	if err != nil {
		return out, err
	}
	out.Summary = rows
	db := database.GetDB()
	if db == nil {
		return out, fmt.Errorf("database unavailable")
	}
	cutoff := time.Now().Add(-database.SubscriptionRetention).Unix()
	out.Events = []AccessEvent{}
	const page = 50
	err = db.Raw(`SELECT e.*,
 COALESCE(e.ip<>p.ip AND e.ip<>'' AND p.ip<>'',0) AS ip_changed,
 COALESCE(e.version<>p.version AND e.version<>'' AND p.version<>'',0) AS version_changed,
 COALESCE(e.os<>p.os AND e.os<>'' AND p.os<>'',0) AS os_changed
 FROM subscription_events e LEFT JOIN subscription_events p ON p.id=(
 SELECT id FROM subscription_events WHERE client_id=e.client_id AND app=e.app AND id<e.id AND at>=? ORDER BY id DESC LIMIT 1)
 WHERE e.client_id=? AND e.at>=? AND (?=0 OR e.id<?) ORDER BY e.id DESC LIMIT ?`, cutoff, id, cutoff, before, before, page+1).Scan(&out.Events).Error
	if err != nil {
		return out, err
	}
	if len(out.Events) > page {
		out.Events = out.Events[:page]
		out.Next = out.Events[page-1].ID
	}
	if id != 0 {
		var client model.Client
		result := db.Select("name", "up", "down", "total_up", "total_down").Where("id=?", id).Limit(1).Find(&client)
		if result.Error != nil {
			return out, result.Error
		}
		if client.Name != "" {
			activity := &AccountActivity{Recording: service.ActivityEnabled(id, client.Name), Up: client.Up + client.TotalUp, Down: client.Down + client.TotalDown, Sources: map[string]int{}}
			for _, s := range service.GetLocalSessions() {
				if s.User != client.Name {
					continue
				}
				activity.Connections++
				if s.SourceIP != "" {
					activity.Sources[s.SourceIP]++
				}
			}
			out.Activity = activity
		}
	}
	out.Auto = !strings.EqualFold(strings.TrimSpace(config.RuntimeEnv("GEOIP_MODE")), "offline")
	out.resolveGeo(ctx, filepath.Join(config.GetDBFolderPath(), "geoip"), db)
	return out, nil
}

func openGeo(dir string, names ...string) (*mmdb.Reader, bool) {
	for _, name := range names {
		if r, err := mmdb.Open(filepath.Join(dir, name+".mmdb")); err == nil {
			return r, strings.HasPrefix(name, "dbip-")
		}
	}
	return nil, false
}

// Open only while displaying a page. Atomic file replacements take effect on refresh.
func (out *AccessDetails) enrich(dir string) {
	out.resolveGeo(context.Background(), dir, nil)
}
func (out *AccessDetails) resolveGeo(ctx context.Context, dir string, db *gorm.DB) {
	city, cityLite := openGeo(dir, "GeoLite2-City", "GeoIP2-City", "dbip-city-lite", "GeoLite2-Country")
	asn, asnLite := openGeo(dir, "GeoLite2-ASN", "GeoIP2-ISP", "dbip-asn-lite")
	out.DBIP = cityLite || asnLite
	if city != nil {
		defer city.Close()
		out.CityDB = true
	}
	if asn != nil {
		defer asn.Close()
		out.ASNDB = true
	}
	entries := map[string]*location{}
	add := func(ip, country string) {
		if _, ok := entries[ip]; ok {
			return
		}
		addr, err := netip.ParseAddr(ip)
		if err != nil || !addr.IsGlobalUnicast() || addr.IsPrivate() {
			return
		}
		g := &location{Country: country}
		entries[ip] = g
		if city != nil {
			var record struct {
				Country struct {
					Code string `maxminddb:"iso_code"`
				} `maxminddb:"country"`
				City struct {
					Names map[string]string `maxminddb:"names"`
				} `maxminddb:"city"`
			}
			if city.Lookup(addr).Decode(&record) == nil {
				if record.Country.Code != "" {
					g.Country = record.Country.Code
				}
				g.City = record.City.Names["en"]
			}
		}
		if asn != nil {
			var record struct {
				ASN uint32 `maxminddb:"autonomous_system_number"`
				Org string `maxminddb:"autonomous_system_organization"`
				ISP string `maxminddb:"isp"`
			}
			if asn.Lookup(addr).Decode(&record) == nil {
				if record.ASN != 0 {
					g.ASN = record.ASN
				}
				if record.ISP != "" {
					g.Network = record.ISP
				} else {
					g.Network = record.Org
				}
			}
		}
	}
	for _, r := range out.Summary {
		add(r.IP, r.Country)
	}
	for _, r := range out.Events {
		add(r.IP, r.Country)
	}
	if out.Auto && db != nil {
		automaticGeo.fill(ctx, db, entries)
	}
	for i, r := range out.Summary {
		if g := entries[r.IP]; g != nil {
			out.Summary[i].Geo = g.text()
		}
	}
	for i, r := range out.Events {
		if g := entries[r.IP]; g != nil {
			out.Events[i].Geo = g.text()
		}
	}
}
