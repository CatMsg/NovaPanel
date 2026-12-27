package sub

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
)

type geoTransport func(*http.Request) (*http.Response, error)

func (f geoTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGeoAutomatic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auto.db")
	if err := database.InitDB(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	var calls atomic.Int32
	provider := &geoProvider{slots: make(chan struct{}, 4), client: &http.Client{Transport: geoTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.Host != "ipwho.is" || r.URL.Path != "/8.8.8.8" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected request %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true,"ip":"8.8.8.8","country_code":"US","city":"Remote","connection":{"asn":15169,"isp":"Google"}}`))}, nil
	})}}
	db := database.GetDB()
	ctx := context.Background()
	for _, ip := range []string{"127.0.0.1", "192.168.1.1", "::1", "::ffff:10.0.0.1", "192.0.2.12", "203.0.113.7", "100.64.0.1", "2001:db8::123", "fc00::1", "fe80::1", "198.18.0.1", "224.0.0.1", "0.0.0.0"} {
		provider.lookup(ctx, db, netip.MustParseAddr(ip))
	}
	provider.fill(ctx, db, map[string]*location{"8.8.8.8": {Country: "US", City: "Local", ASN: 15169, Network: "local"}})
	if calls.Load() != 0 {
		t.Fatal("local or special address sent")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			g := &location{Country: "US", City: "Local"}
			provider.fill(ctx, db, map[string]*location{"8.8.8.8": g})
			if g.text() != "US Local AS15169 Google" {
				t.Errorf("merge %v", g)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	if err := database.InitDB(path); err != nil {
		t.Fatal(err)
	}
	db = database.GetDB()
	addr := netip.MustParseAddr("8.8.8.8")
	if !provider.lookup(ctx, db, addr).complete() || calls.Load() != 1 {
		t.Fatal("cache miss on reopen")
	}
	var expires int64
	if err := db.Raw("SELECT expires FROM subscription_geo_cache").Scan(&expires).Error; err != nil || expires < time.Now().Add(30*24*time.Hour-time.Minute).Unix() {
		t.Fatal("wrong TTL", err)
	}
	if err := db.Exec("UPDATE subscription_geo_cache SET expires=0").Error; err != nil {
		t.Fatal(err)
	}
	provider.lookup(ctx, db, addr)
	if calls.Load() != 2 {
		t.Fatal("expired entry reused")
	}
}

func TestGeoCloudflareAndOffline(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("CF-IPCountry", "jp")
	if cfCountry(r, false) != "" || cfCountry(r, true) != "JP" {
		t.Fatal("country trust")
	}
	for _, v := range []string{"T1", "XX", "US,CN", "abc"} {
		r.Header.Set("CF-IPCountry", v)
		if cfCountry(r, true) != "" {
			t.Fatal(v)
		}
	}
	dir := t.TempDir()
	t.Setenv("NOVAS_GEOIP_MODE", "offline")
	t.Setenv("NOVAS_DB_FOLDER", dir)
	if err := database.InitDB(filepath.Join(dir, "offline.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	if err := database.GetDB().Exec("INSERT INTO subscription_events(client_id,app,version,ip,format,os,via_cf,at,country) VALUES(0,'test','','8.8.8.8','raw','',1,?,'JP')", time.Now().Unix()).Error; err != nil {
		t.Fatal(err)
	}
	d, err := SubscriptionDetails(0, 0)
	if err != nil || d.Auto || len(d.Events) != 1 || d.Events[0].Geo != "JP" || d.Summary[0].Geo != "JP" {
		t.Fatal(d, err)
	}
	var n int
	if err := database.GetDB().Raw("SELECT count(*) FROM subscription_geo_cache").Scan(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
func TestGeoLimited(t *testing.T) {
	var calls int
	p := geoProvider{client: &http.Client{Transport: geoTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"60"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}}
	for range 2 {
		if g := p.fetch(context.Background(), netip.MustParseAddr("8.8.8.8")); g.text() != "" {
			t.Fatal(g)
		}
	}
	if calls != 1 {
		t.Fatal("retry after not respected")
	}
}
func TestGeoProviderLive(t *testing.T) {
	if os.Getenv("NOVAPANEL_TEST_GEO_ONLINE") != "1" {
		t.Skip("optional online smoke test")
	}
	g := automaticGeo.fetch(context.Background(), netip.MustParseAddr("8.8.8.8"))
	if g.ASN != 15169 || g.Country != "US" {
		t.Fatal(g)
	}
	t.Log(g.text())
}

func TestGeoOfflineFailurePreservesCountry(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "network.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	var calls atomic.Int32
	p := geoProvider{slots: make(chan struct{}, 1), client: &http.Client{Transport: geoTransport(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, io.ErrUnexpectedEOF
	})}}
	g := &location{Country: "US"}
	for range 2 {
		p.fill(context.Background(), database.GetDB(), map[string]*location{"8.8.8.8": g})
	}
	if calls.Load() != 1 || g.text() != "US" {
		t.Fatal(calls.Load(), g)
	}
}
