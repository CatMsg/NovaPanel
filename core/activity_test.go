package core

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/sagernet/sing-box/adapter"
)

func TestActivityProbeBoundaries(t *testing.T) {
	p := &activityProbe{}
	for _, chunk := range []string{"GET /news/12?pa", "ge=2&secret=private HTTP/1.1\r", "\nCookie: hidden\r\nHost: Site.Example:80\r\n\r\nGET /other HTTP/1.1\r\n"} {
		p.observe([]byte(chunk), false)
	}
	p.observe([]byte("HTTP/1.1 200 OK\r\nContent-T"), true)
	p.observe([]byte("ype: text/html; charset=utf-8\r\nSet-Cookie: secret\r\n\r\nbody"), true)
	e := p.fields
	if e.Method != "GET" || e.Domain != "site.example" || e.Target != "/news/12?page=2" || e.Status != 200 || e.Media != "text/html" {
		t.Fatalf("%+v", e)
	}
	if got := activityTarget("/sub/private/extra?token=x"); strings.Contains(got, "private") || strings.Contains(got, "extra") {
		t.Fatal(got)
	}
	for _, s := range []string{"\x16\x03\x03GET / HTTP/1.1\r\n", "CONNECT foo:443 HTTP/1.1\r\n\r\n", "GET " + strings.Repeat("x", 18000) + " HTTP/1.1\r\n", "PRI * HTTP/2.0\r\n\r\nBAD"} {
		q := &activityProbe{}
		q.observe([]byte(s), false)
		if q.fields.Method != "" || !q.finished || q.parser != nil {
			t.Fatal("unexpected parsed HTTP")
		}
	}
}

func TestActivityRoutedConnection(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "activity.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	db := database.GetDB()
	client := model.Client{Name: "alice", Enable: true}
	if err := db.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	c := NewConnTracker()
	send := func(protocol string, disable bool) {
		proxy, peer := net.Pipe()
		defer peer.Close()
		_ = peer.SetDeadline(time.Now().Add(3 * time.Second))
		_ = proxy.SetDeadline(time.Now().Add(3 * time.Second))
		conn := c.RoutedConnection(context.Background(), proxy, adapter.InboundContext{User: "alice", Protocol: protocol}, nil, &lifecycleTestComponent{tag: "direct"})
		exchange := func(from, to net.Conn, s string) {
			done := make(chan error, 1)
			go func() { _, err := io.WriteString(from, s); done <- err }()
			buf := make([]byte, len(s))
			if _, err := io.ReadFull(to, buf); err != nil || string(buf) != s {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		exchange(peer, conn, "GET /article/42?page=3&token=private HTTP/1.1\r\nHost: example.org\r\nAuthorization: hidden\r\n\r\n")
		exchange(conn, peer, "HTTP/1.1 201 Created\r\nContent-Type: text/plain\r\n\r\nsecret")
		if disable {
			c.setActivity(client.Id, client.Name, false)
		}
		conn.Close()
		conn.Close()
	}
	send("http", false)
	c.setActivity(client.Id, client.Name, true)
	send("http", true)
	c.setActivity(client.Id, client.Name, true)
	send("tls", false)
	send("", false)
	var payloads []string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if err := db.Table("network_activity").Order("id").Pluck("payload", &payloads).Error; err != nil {
			t.Fatal(err)
		}
		if len(payloads) >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(payloads) != 2 {
		t.Fatalf("got %d events", len(payloads))
	}
	for _, raw := range payloads {
		var event Activity
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatal(err)
		}
		if event.Upload == 0 || event.Download == 0 || strings.Contains(raw, "private") || strings.Contains(raw, "hidden") || strings.Contains(raw, "secret") {
			t.Fatal(raw)
		}
		// A routing hint of "tls" must not suppress a clear HTTP request.
		if event.Protocol != "HTTP/1.1" || event.Method != "GET" || (event.Status != 201 || event.Target != "/article/42?page=3" || event.Domain != "example.org") {
			t.Fatal(raw)
		}
	}
	if err := db.Delete(&client).Error; err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Table("network_activity").Count(&count).Error; err != nil || count != 0 {
		t.Fatal(err, count)
	}
}

func TestActivityHTTPProxyLoopback(t *testing.T) {
	initHTTPProxyTestDatabase(t)
	db := database.GetDB()
	var user model.Client
	if err := db.Where("name=?", httpProxyTestUser).First(&user).Error; err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "sensitive" || r.Header.Get("Cookie") != "test=private" {
			t.Error("forwarded request was altered")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(202)
		_, _ = io.WriteString(w, "response-body")
	}))
	defer origin.Close()
	tlsFiles := makeHTTPProxyTestTLS(t)
	port := portFromAddress(t, reserveLoopbackPort(t))
	server := startHTTPProxyTestCore(t, httpProxyServerConfig(port, []int{1}, tlsFiles)).GetInstance()
	if !server.ConnTracker().ActivityEnabled(user.Id, user.Name) {
		t.Fatal("existing account disabled by default")
	}
	if err := server.ConnTracker().StartCapture(user.Name, 30, 64); err != nil {
		t.Fatal(err)
	}
	version := 1
	client := startHTTPProxyTestBox(t, httpProxyClientConfig(port, &version, user.Name, httpProxyTestPassword, tlsFiles))
	proxy, ok := client.Outbound().Outbound("proxy")
	if !ok {
		t.Fatal("missing outbound")
	}
	address := socksaddrForTest(t, origin.Listener.Addr().String())
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return proxy.DialContext(ctx, "tcp", address)
	}}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequest("GET", "http://site.example/news/42?page=3&token=sensitive", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Cookie", "test=private")
	resp, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 202 || string(body) != "response-body" {
		t.Fatal(resp.StatusCode, string(body), err)
	}
	checkCaptureProxy(t, server.ConnTracker(), func(ctx context.Context, _, addr string) (net.Conn, error) {
		return proxy.DialContext(ctx, "tcp", socksaddrForTest(t, addr))
	})
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		var rows []string
		if err := db.Table("network_activity").Where("client_id=? AND payload LIKE ?", user.Id, "%news%").Pluck("payload", &rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) > 0 {
			var e Activity
			if err := json.Unmarshal([]byte(rows[0]), &e); err != nil {
				t.Fatal(err)
			}
			if e.Method != "GET" || e.Status != 202 || e.Media != "text/html" || e.Domain != "site.example" || e.Target != "/news/42?page=3" || strings.Contains(rows[0], "private") || strings.Contains(rows[0], "sensitive") || strings.Contains(rows[0], "response-body") {
				t.Fatal(rows)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("activity not recorded")
}

func TestActivityRenameStopsExistingProbe(t *testing.T) {
	tracker := &ConnTracker{}
	tracker.setActivity(1, "old", true)
	p := &activityProbe{owner: tracker.owners["old"]}
	tracker.setActivity(1, "new", true)
	p.observe([]byte("GET /news HTTP/1.1\r\nHost: site.example\r\n\r\n"), false)
	if p.fields.Method != "" || tracker.ActivityEnabled(1, "old") || !tracker.ActivityEnabled(1, "new") {
		t.Fatal("stale activity selection")
	}
	if got := activityTarget("/news?lang=secret&locale=zh-CN"); got != "/news?locale=zh-CN" {
		t.Fatal(got)
	}
}

func TestActivityDefaultAndPersistentOptOut(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "defaults.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	db := database.GetDB()
	tracker := NewConnTracker()
	reload := func() {
		t.Helper()
		if err := tracker.ReloadActivity(); err != nil {
			t.Fatal(err)
		}
	}
	reload()
	a := model.Client{Name: "test-default", Enable: true}
	if err := db.Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	reload()
	o := tracker.owners[a.Name]
	reload()
	if o == nil || tracker.owners[a.Name] != o || tracker.ActivityEnabled(0, "") {
		t.Fatal("unexpected account selection")
	}
	if err := tracker.ConfigureActivity(a.Id, false); err != nil {
		t.Fatal(err)
	}
	if !o.stopped.Load() {
		t.Fatal("probe still active")
	}
	if err := db.Model(&a).Update("name", "renamed").Error; err != nil {
		t.Fatal(err)
	}
	tracker = NewConnTracker()
	reload()
	if tracker.ActivityEnabled(a.Id, "renamed") {
		t.Fatal("lost opt-out")
	}
	if err := tracker.ConfigureActivity(a.Id, true); err != nil {
		t.Fatal(err)
	}
	tracker = NewConnTracker()
	reload()
	if !tracker.ActivityEnabled(a.Id, "renamed") {
		t.Fatal("lost opt-in")
	}
	if err := tracker.ConfigureActivity(a.Id, false); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&a).Error; err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Table("activity_disabled").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("orphan preference: %d %v", count, err)
	}
}
