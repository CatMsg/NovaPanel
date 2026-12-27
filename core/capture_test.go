package core

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"github.com/miekg/dns"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func checkCaptureProxy(t *testing.T, c *ConnTracker, dial func(context.Context, string, string) (net.Conn, error)) {
	t.Helper()
	// The client can finish its read before the proxy Write returns and
	// publishes the response. Status and media may arrive in separate reads.
	var data []byte
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, data = c.Capture("export")
		if bytes.Contains(data, []byte("GET /news/42?page=3")) && bytes.Contains(data, []byte(`"detail":"202`)) && bytes.Contains(data, []byte("text/html")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing clear HTTP")
		}
		time.Sleep(time.Millisecond)
	}
	for _, s := range []string{"private", "sensitive", "response-body"} {
		if bytes.Contains(data, []byte(s)) {
			t.Fatal("payload in export")
		}
	}
	checkHTTP2Proxy(t, c, dial)
	c.Capture("clear")
	if err := c.StartCapture(httpProxyTestUser, 30, 64); err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "encrypted-body") }))
	defer origin.Close()
	pool := x509.NewCertPool()
	pool.AddCert(origin.Certificate())
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dial(ctx, network, origin.Listener.Addr().String())
	}}
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: "example.com", NextProtos: []string{"http/1.1"}}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get("https://example.com/hidden-path")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(body) != "encrypted-body" {
		t.Fatal("broken HTTPS response")
	}
	_, data = c.Capture("export")
	if !bytes.Contains(data, []byte("SNI=example.com")) || !bytes.Contains(data, []byte("ALPN=http/1.1")) || bytes.Contains(data, []byte("hidden-path")) || bytes.Contains(data, []byte("encrypted-body")) {
		t.Fatal("invalid TLS summary")
	}
}

func TestCaptureBoundaries(t *testing.T) {
	c := NewConnTracker()
	c.setActivity(1, "alice", true)
	if c.StartCapture("unknown", 10, 64) == nil || c.StartCapture("alice", 301, 64) == nil || c.StartCapture("alice", 1, 8192) == nil {
		t.Fatal("invalid capture accepted")
	}
	if err := c.StartCapture("alice", 30, 64); err != nil {
		t.Fatal(err)
	}
	if c.StartCapture("alice", 30, 64) == nil {
		t.Fatal("overwrote active capture")
	}
	info := &ConnectionInfo{ID: "test", Type: "tcp", Protocol: "tls", Destination: "site.example:443", User: "alice"}
	c.trackConnection("test", info)
	other := &ConnectionInfo{User: "bob"}
	c.trackConnection("other", other)
	if other.flow != nil {
		t.Fatal("wrong account")
	}
	info.flow.observe([]byte("GE"), false, "")
	info.flow.observe([]byte("T /clear HTTP/1.1\r\nHost: site.example\r\n\r\n"), false, "")
	udp := &ConnectionInfo{ID: "dns", Type: "udp", User: "alice"}
	c.trackConnection("dns", udp)
	q, err := new(dns.Msg).SetQuestion("site.example.", dns.TypeA).Pack()
	if err != nil {
		t.Fatal(err)
	}
	udp.flow.observe(q, false, "192.0.2.1:53")
	_, raw := c.Capture("export")
	if !bytes.Contains(raw, []byte("GET /clear")) || !bytes.Contains(raw, []byte("site.example. A")) {
		t.Fatal("missing DNS or HTTP")
	}
	for i := 0; i < 1100; i++ {
		info.flow.observe([]byte("test"), true, "")
	}
	v, data := c.Capture("export")
	if v.State != "full" || v.Size > 65536 || v.Size != len(data) || len(v.Events) != 100 || binary.LittleEndian.Uint32(data[20:]) != 147 {
		t.Fatal(v.State, v.Size)
	}
	n := 0
	for p := data[24:]; len(p) > 0; n++ {
		size := int(binary.LittleEndian.Uint32(p[8:]))
		if !json.Valid(p[16 : 16+size]) {
			t.Fatal("bad record")
		}
		p = p[16+size:]
	}
	if n != v.Count {
		t.Fatal("record count")
	}
	c.Capture("clear")
	if err := c.StartCapture("alice", 1, 64); err != nil {
		t.Fatal(err)
	}
	c.capture.view.Until = time.Now().Add(-time.Second)
	if v, _ := c.Capture("status"); v.State != "stopped" {
		t.Fatal("did not expire")
	}
	c.Capture("clear")
	if _, data := c.Capture("export"); len(data) != 0 {
		t.Fatal("not cleared")
	}
}

func TestCaptureConcurrentStop(t *testing.T) {
	c := NewConnTracker()
	c.setActivity(1, "alice", true)
	if err := c.StartCapture("alice", 30, 256); err != nil {
		t.Fatal(err)
	}
	info := &ConnectionInfo{ID: "test", Type: "tcp", User: "alice"}
	c.trackConnection("test", info)
	info.flow.observe([]byte("GET /a HTTP/1.1\r\nHost: example.com\r\n\r\n"), false, "")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 500; i++ {
			info.flow.observe([]byte("payload"), true, "")
		}
	}()
	for i := 0; i < 10; i++ {
		c.Capture("export")
	}
	before, _ := c.Capture("stop")
	<-done
	after, _ := c.Capture("status")
	if before.Count != after.Count || after.State != "stopped" {
		t.Fatal("late write after stop")
	}
	c.Capture("clear")
	if err := c.StartCapture("alice", 30, 64); err != nil {
		t.Fatal(err)
	}
	c.setActivity(1, "alice", false)
	if v, _ := c.Capture("status"); v.State != "stopped" {
		t.Fatal("capture remained enabled")
	}
}

func TestCaptureSegmentedHello(t *testing.T) {
	// Synthetic ClientHello split inside both its length and its extension list.
	field := func(b []byte) []byte { return append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...) }
	ext := func(kind uint16, v []byte) []byte {
		return append(binary.BigEndian.AppendUint16(nil, kind), field(v)...)
	}
	names := field(append([]byte{0}, field([]byte("test.example"))...))
	extensions := ext(16, field([]byte("\x02h2\x02h3\x02h4\x02h5")))
	extensions = append(extensions, ext(0, names)...)
	extensions = append(extensions, ext(0xfe0d, []byte{0})...)
	body := append([]byte{3, 3}, make([]byte, 32)...)
	body = append(body, 0, 0, 2, 19, 1, 1, 0)
	body = append(body, field(extensions)...)
	msg := append([]byte{1, 0}, field(body)...)
	record := func(b []byte) []byte { return append([]byte{22, 3, 3}, field(b)...) }
	data := append(record(msg[:2]), record(msg[2:50])...)
	data = append(data, record(msg[50:])...)
	for step := 1; step <= len(data); step++ {
		var r helloReader
		var got string
		for i := 0; i < len(data); i += step {
			got += r.feed(data[i:min(i+step, len(data))])
		}
		if got != "ClientHello SNI=test.example ALPN=h2 ALPN=h3 ALPN=h4 ALPN=h5 ECH extension" || r.message != nil || r.feed(data) != "" {
			t.Fatalf("chunk %d: %q", step, got)
		}
	}
	for _, bad := range [][]byte{{22, 3, 3, 0, 0}, {22, 3, 3, 255, 255}, record([]byte{1, 1, 0, 0}), record([]byte{2, 0, 0, 0}), record([]byte{1, 0, 0, 0})} {
		var r helloReader
		if r.feed(bad) != "" || !r.done || r.message != nil {
			t.Fatal("invalid hello accepted")
		}
	}
}

func TestCaptureProtocolEvidence(t *testing.T) {
	c := NewConnTracker()
	c.setActivity(1, "alice", true)
	if err := c.StartCapture("alice", 10, 64); err != nil {
		t.Fatal(err)
	}
	i := &ConnectionInfo{ID: "example", User: "alice", Type: "tcp", Protocol: "tls"}
	c.trackConnection(i.ID, i)
	for n, s := range []string{"GE", "T /news HTTP/1.1\r\n", "Host: test.example\r\n\r\n", "HTTP/1.1 200 OK\r\n", "Content-Type: text/plain\r\n\r\n", "payload"} {
		i.flow.observe([]byte(s), n >= 3, "")
	}
	v, data := c.Capture("export")
	if bytes.Count(data, []byte("GET /news")) != 1 || bytes.Count(data, []byte("200")) < 1 || bytes.Contains(data, []byte("payload")) {
		t.Fatal("unexpected details")
	}
	for n, raw := range v.Events {
		var e captureEvent
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatal(err)
		}
		if e.Hint != "tls" || (n < 2 && e.Protocol != "") || (n >= 2 && e.Protocol != "HTTP/1.1") {
			t.Fatal(e)
		}
		if e.Detail != []string{"", "", "GET /news", "", "200 text/plain", ""}[n] {
			t.Fatal(e)
		}
	}
}
