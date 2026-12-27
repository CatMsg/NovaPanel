package core

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"

	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/crypto/cryptobyte"
)

// One short-lived local capture. Only diagnostic fields reach the export.
type CaptureView struct {
	User   string            `json:"user"`
	Until  time.Time         `json:"until"`
	State  string            `json:"state"`
	Size   int               `json:"size"`
	Limit  int               `json:"limit"`
	Count  int               `json:"count"`
	Events []json.RawMessage `json:"events"`
}
type capture struct {
	mu      sync.Mutex
	stopped atomic.Bool
	view    CaptureView
	owner   *activityOwner
	data    []byte
}
type captureFlow struct {
	session *capture
	mu      sync.Mutex
	http    httpObserver
	event   captureEvent
	hello   helloReader
}
type captureEvent struct {
	Exchange      uint32    `json:"exchange,omitempty"`
	ContentLength *int64    `json:"contentLength,omitempty"`
	Hint          string    `json:"hint,omitempty"`
	At            time.Time `json:"at"`
	ID            string    `json:"id"`
	Network       string    `json:"network"`
	Source        string    `json:"source"`
	Destination   string    `json:"destination"`
	Domain        string    `json:"domain,omitempty"`
	Direction     string    `json:"direction"`
	Bytes         int       `json:"bytes"`
	Protocol      string    `json:"protocol,omitempty"`
	Detail        string    `json:"detail,omitempty"`
}

func (c *ConnTracker) StartCapture(user string, seconds, kib int) error {
	if seconds < 1 || seconds > 300 || kib < 64 || kib > 4096 {
		return errors.New("invalid duration or size")
	}
	c.access.Lock()
	defer c.access.Unlock()
	owner := c.owners[user]
	if owner == nil || user == "" {
		return errors.New("select a local account with activity enabled")
	}
	if c.capture != nil {
		return errors.New("clear previous capture before starting")
	}
	s := &capture{owner: owner, view: CaptureView{User: user, Until: time.Now().Add(time.Duration(seconds) * time.Second), State: "running", Size: 24, Limit: kib * 1024}}
	// Classic PCAP, little endian, microseconds, LINKTYPE_USER0 (JSON).
	s.data = binary.LittleEndian.AppendUint32(nil, 0xa1b2c3d4)
	for _, v := range []uint32{0x00040002, 0, 0, 65535, 147} {
		s.data = binary.LittleEndian.AppendUint32(s.data, v)
	}
	c.capture = s
	return nil
}
func (s *capture) active() bool {
	if s.stopped.Load() {
		return false
	}
	if s.owner.stopped.Load() || !time.Now().Before(s.view.Until) {
		s.stop("stopped", false)
		return false
	}
	return true
}
func (s *capture) stop(reason string, clear bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped.Swap(true) || clear {
		s.view.State = reason
	}
	if clear {
		s.data = nil
		s.view.Events = nil
	}
}
func (c *ConnTracker) Capture(action string) (CaptureView, []byte) {
	c.access.Lock()
	s := c.capture
	if action == "clear" {
		c.capture = nil
	}
	c.access.Unlock()
	if s == nil {
		return CaptureView{State: "idle"}, nil
	}
	if action == "clear" {
		s.stop("cleared", true)
		return CaptureView{State: "idle"}, nil
	}
	if action == "stop" {
		s.stop("stopped", false)
	}
	s.active()
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.view
	v.Events = append([]json.RawMessage(nil), v.Events...)
	if action == "export" {
		return v, append([]byte(nil), s.data...)
	}
	return v, nil
}
func (s *capture) add(e captureEvent) {
	raw, err := json.Marshal(e)
	if err != nil || len(raw) > 65535 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped.Load() || s.owner.stopped.Load() || !time.Now().Before(s.view.Until) {
		return
	}
	if len(s.data)+16+len(raw) > s.view.Limit {
		s.view.State = "full"
		s.stopped.Store(true)
		return
	}
	for _, v := range []uint32{uint32(e.At.Unix()), uint32(e.At.Nanosecond() / 1000), uint32(len(raw)), uint32(len(raw))} {
		s.data = binary.LittleEndian.AppendUint32(s.data, v)
	}
	s.data = append(s.data, raw...)
	s.view.Size = len(s.data)
	s.view.Count++
	if len(s.view.Events) >= 100 {
		s.view.Events = s.view.Events[1:]
	}
	s.view.Events = append(s.view.Events, raw)
}
func (f *captureFlow) observe(b []byte, down bool, dest string) {
	if f == nil || len(b) == 0 || !f.session.active() {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	e := f.event
	e.At = time.Now()
	e.Bytes = len(b)
	e.Direction = "↑"
	if down {
		e.Direction = "↓"
	}
	if dest != "" {
		e.Destination = dest
	}
	if e.Network == "udp" {
		if _, port, _ := net.SplitHostPort(e.Destination); port == "53" && len(b) >= 12 && len(b) <= 4096 && binary.BigEndian.Uint16(b[4:]) == 1 {
			name, off, err := dns.UnpackDomainName(b, 12)
			if err == nil && off+4 <= len(b) && safeHost.MatchString(name) {
				e.Protocol = "DNS"
				e.Detail = name + " " + dns.Type(binary.BigEndian.Uint16(b[off:])).String()
				if down {
					e.Detail += " " + dns.RcodeToString[int(b[3]&15)]
				}
			}
		}
	} else {
		if !down {
			if detail := f.hello.feed(b); detail != "" {
				e.Protocol = "TLS"
				f.event.Protocol = "TLS"
				e.Detail = detail
			}
		}
		sent := false
		f.http.feed(b, down, func(m httpSummary) {
			row := e
			row.Protocol = f.http.version
			row.Exchange = m.id
			row.Detail = m.detail()
			if m.domain != "" {
				row.Domain = m.domain
			}
			if m.length >= 0 {
				row.ContentLength = &m.length
			}
			if sent {
				row.Bytes = 0
			}
			f.session.add(row)
			sent = true
		})
		if sent {
			return
		}
		if f.http.version != "" && f.http.version != "pending" {
			e.Protocol = f.http.version
		}
	}
	f.session.add(e)
}

// Buffer only the first handshake message. TCP boundaries need not align
// with TLS records, and the ClientHello can span multiple records.
type helloReader struct {
	header                   [5]byte
	used, remaining, records int
	message                  []byte
	done                     bool
}

func (r *helloReader) feed(p []byte) string {
	const maxHello = 16 << 10
	if r.done {
		return ""
	}
	for {
		if len(p) == 0 {
			return ""
		}
		if r.remaining == 0 {
			n := copy(r.header[r.used:], p)
			r.used += n
			p = p[n:]
			if r.header[0] != 22 {
				break
			}
			if r.used < 5 {
				return ""
			}
			r.used = 0
			r.records++
			r.remaining = int(binary.BigEndian.Uint16(r.header[3:]))
			if r.header[1] != 3 || r.header[2] > 3 || r.records > 32 || r.remaining == 0 || r.remaining > maxHello {
				break
			}
		}
		n := min(len(p), r.remaining, maxHello-len(r.message))
		r.message = append(r.message, p[:n]...)
		p = p[n:]
		r.remaining -= n
		if len(r.message) == 0 {
			continue
		}
		if r.message[0] != 1 {
			break
		}
		if len(r.message) < 4 {
			continue
		}
		expected := 4 + int(r.message[1])<<16 + int(binary.BigEndian.Uint16(r.message[2:]))
		if expected > maxHello {
			break
		}
		if len(r.message) >= expected {
			detail := helloSummary(r.message[:expected])
			*r = helloReader{done: true}
			return detail
		}
	}
	*r = helloReader{done: true}
	return ""
}

func helloSummary(data []byte) string {
	h := cryptobyte.String(data)
	var body, tmp, ext cryptobyte.String
	if len(data) == 0 || data[0] != 1 || !h.Skip(1) || !h.ReadUint24LengthPrefixed(&body) {
		return ""
	}
	// Legacy version and random, session ID, cipher suites, compression, extensions.
	if !body.Skip(34) || !body.ReadUint8LengthPrefixed(&tmp) ||
		!body.ReadUint16LengthPrefixed(&tmp) || !body.ReadUint8LengthPrefixed(&tmp) ||
		!body.ReadUint16LengthPrefixed(&ext) {
		return ""
	}
	var names, protocols []string
	ech := false
	for !ext.Empty() {
		var kind uint16
		var val, list, item cryptobyte.String
		if !ext.ReadUint16(&kind) || !ext.ReadUint16LengthPrefixed(&val) {
			return ""
		}
		if kind == 0xfe0d {
			ech = true
			continue
		}
		if !val.ReadUint16LengthPrefixed(&list) {
			continue
		}
		switch kind {
		case 0:
			if len(list) > 0 && list[0] == 0 && list.Skip(1) && list.ReadUint16LengthPrefixed(&item) && safeHost.Match(item) {
				names = []string{"SNI=" + string(item)}
			}
		case 16:
			for len(protocols) < 4 && list.ReadUint8LengthPrefixed(&item) {
				if safeMedia.Match(item) || safeHost.Match(item) {
					protocols = append(protocols, "ALPN="+string(item))
				}
			}
		}
	}
	out := append([]string{"ClientHello"}, names...)
	out = append(out, protocols...)
	if ech {
		out = append(out, "ECH extension")
	}
	return strings.Join(out, " ")
}
