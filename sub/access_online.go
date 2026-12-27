package sub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

type location struct {
	Country, City, Network string
	ASN                    uint32
}

func (g location) complete() bool {
	return g.Country != "" && g.City != "" && g.ASN != 0 && g.Network != ""
}
func (g location) merge(extra location) location {
	if g.Country == "" {
		g.Country = extra.Country
	}
	if g.City == "" && (extra.Country == "" || g.Country == extra.Country) {
		g.City = extra.City
	}
	if g.ASN == 0 {
		g.ASN = extra.ASN
	}
	if g.Network == "" && (extra.ASN == 0 || g.ASN == extra.ASN) {
		g.Network = extra.Network
	}
	return g
}
func (g location) text() string {
	asn := ""
	if g.ASN != 0 {
		asn = fmt.Sprintf("AS%d", g.ASN)
	}
	var parts []string
	for _, s := range []string{g.Country, g.City, asn, g.Network} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

var specialRanges = func() []netip.Prefix {
	var list []netip.Prefix
	for _, s := range strings.Fields(`0.0.0.0/8 100.64.0.0/10 192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 240.0.0.0/4 2001::/23 2001:db8::/32 2002::/16 3fff::/20`) {
		list = append(list, netip.MustParsePrefix(s))
	}
	return list
}()
var publicV6 = netip.MustParsePrefix("2000::/3")

func externalAddress(a netip.Addr) bool {
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.Zone() != "" || (a.Is6() && !publicV6.Contains(a)) {
		return false
	}
	for _, r := range specialRanges {
		if r.Contains(a) {
			return false
		}
	}
	return true
}

type geoProvider struct {
	client  *http.Client
	group   singleflight.Group
	slots   chan struct{}
	retryAt atomic.Int64
}

var automaticGeo = &geoProvider{client: &http.Client{Timeout: 1500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, slots: make(chan struct{}, 4)}

func (p *geoProvider) fetch(ctx context.Context, a netip.Addr) location {
	if p.retryAt.Load() > time.Now().Unix() {
		return location{}
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "https://ipwho.is/"+a.String()+"?fields=ip,success,country_code,city,connection", nil)
	if err != nil {
		return location{}
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return location{}
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		delay, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		if delay < 1 || delay > 86400 {
			delay = 86400
		}
		p.retryAt.Store(time.Now().Unix() + int64(delay))
	}
	if resp.StatusCode != 200 {
		return location{}
	}
	var body struct {
		IP         netip.Addr
		Success    bool
		Country    string `json:"country_code"`
		City       string
		Connection struct {
			ASN      uint32
			ISP, Org string
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&body) != nil || !body.Success || body.IP != a {
		return location{}
	}
	org := body.Connection.ISP
	if org == "" {
		org = body.Connection.Org
	}
	if len(org) > 200 || len(body.City) > 150 || len(body.Country) > 2 {
		return location{}
	}
	return location{Country: body.Country, City: body.City, Network: org, ASN: body.Connection.ASN}
}

func (p *geoProvider) lookup(ctx context.Context, db *gorm.DB, a netip.Addr) location {
	if !externalAddress(a) || ctx.Err() != nil {
		return location{}
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(a.String())))
	v, _, _ := p.group.Do(key, func() (any, error) {
		var cached struct{ Payload string }
		now := time.Now().Unix()
		if db.WithContext(ctx).Raw("SELECT payload FROM subscription_geo_cache WHERE key=? AND expires>?", key, now).Scan(&cached).Error != nil {
			return location{}, nil
		}
		var value location
		if cached.Payload != "" && json.Unmarshal([]byte(cached.Payload), &value) == nil {
			return value, nil
		}
		select {
		case p.slots <- struct{}{}:
			defer func() { <-p.slots }()
		case <-ctx.Done():
			return location{}, nil
		}
		value = p.fetch(ctx, a)
		ttl := database.SubscriptionRetention
		if value == (location{}) {
			ttl = 5 * time.Minute
		}
		payload, _ := json.Marshal(value)
		db.WithContext(ctx).Exec("INSERT OR REPLACE INTO subscription_geo_cache(key,payload,expires) VALUES(?,?,?)", key, string(payload), now+int64(ttl/time.Second))
		return value, nil
	})
	return v.(location)
}

// Bound the entire page, not just each request. A failed lookup leaves local fields intact.
func (p *geoProvider) fill(ctx context.Context, db *gorm.DB, entries map[string]*location) {
	ctx, cancel := context.WithTimeout(ctx, 2200*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	for ip, g := range entries {
		a, err := netip.ParseAddr(ip)
		if err != nil || !externalAddress(a) || g.complete() {
			continue
		}
		wg.Go(func() { *g = g.merge(p.lookup(ctx, db, a)) })
	}
	wg.Wait()
}
