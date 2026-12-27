package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func checkHTTP2Proxy(t *testing.T, c *ConnTracker, dial func(context.Context, string, string) (net.Conn, error)) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Header.Get("Cookie") != "private-cookie" {
			t.Error("request changed")
		}
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(201)
		io.WriteString(w, "ok-body")
	}))
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	defer srv.Close()
	tr := &http.Transport{Protocols: srv.Config.Protocols, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dial(ctx, "tcp", srv.Listener.Addr().String())
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 4 * time.Second}
	for _, path := range []string{"/first", "/second"} {
		req, _ := http.NewRequest("GET", "http://h2.example"+path+"?token=hidden-query", nil)
		req.Header.Set("Cookie", "private-cookie")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(b) != "ok-body" || res.StatusCode != 201 {
			t.Fatal("changed response")
		}
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		v, data := c.Capture("export")
		for _, s := range []string{"hidden-query", "private-cookie", "ok-body"} {
			if bytes.Contains(data, []byte(s)) {
				t.Fatal("payload retained")
			}
		}
		var details []string
		var id string
		for _, raw := range v.Events {
			var e captureEvent
			if err := json.Unmarshal(raw, &e); err != nil {
				t.Fatal(err)
			}
			if e.Protocol == "HTTP/2" && e.Exchange > 0 {
				if id != "" && id != e.ID {
					t.Fatal("connection not reused")
				}
				id = e.ID
				if e.Domain != "h2.example" {
					t.Fatal(e)
				}
				details = append(details, e.Detail)
			}
		}
		if strings.Join(details, "|") == "GET /first|201 text/plain|GET /second|201 text/plain" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("missing HTTP/2 exchanges")
}

func TestObserverKeepAlive(t *testing.T) {
	req := "POST /one HTTP/1.1\r\nHost: a.example\r\nContent-Length: 4\r\n\r\nbodyHEAD /two HTTP/1.1\r\nHost: b.example\r\n\r\nGET /three HTTP/1.1\r\nHost: c.example\r\n\r\n"
	res := "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4;ext=x\r\nbody\r\n0\r\nX-Test: ignored\r\n\r\nHTTP/1.1 200 OK\r\nContent-Length: 9000\r\n\r\nHTTP/1.1 204 No Content\r\n\r\n"
	for _, step := range []int{1, 7, 1024} {
		h := new(httpObserver)
		var got []httpSummary
		for j, s := range []string{req, res} {
			for len(s) > 0 {
				n := min(step, len(s))
				h.feed([]byte(s[:n]), j == 1, func(m httpSummary) { got = append(got, m) })
				s = s[n:]
			}
		}
		if len(got) != 6 || got[2].path != "/three" || got[5].status != 204 {
			t.Fatalf("%+v", got)
		}
		for i, m := range got {
			if m.id != uint32(i%3+1) {
				t.Fatal(m)
			}
		}
	}
}

func TestObserverHTTP2Multiplex(t *testing.T) {
	var h httpObserver
	var p activityProbe
	var got []httpSummary
	for _, down := range []bool{false, true} {
		var wire, block bytes.Buffer
		if !down {
			wire.WriteString(http2.ClientPreface)
		}
		fr := http2.NewFramer(&wire, nil)
		enc := hpack.NewEncoder(&block)
		ids := []uint32{1, 3}
		if down {
			ids = []uint32{3, 1}
		}
		for _, id := range ids {
			block.Reset()
			fields := []hpack.HeaderField{{Name: ":method", Value: "GET"}, {Name: ":scheme", Value: "https"}, {Name: ":authority", Value: "a.example"}, {Name: ":path", Value: "/a"}}
			if down {
				fields = []hpack.HeaderField{{Name: ":status", Value: "200"}, {Name: "content-type", Value: "application/json"}}
			}
			for _, f := range fields {
				if err := enc.WriteField(f); err != nil {
					t.Fatal(err)
				}
			}
			if err := fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block.Bytes()[:1]}); err != nil {
				t.Fatal(err)
			}
			if err := fr.WriteContinuation(id, true, block.Bytes()[1:]); err != nil {
				t.Fatal(err)
			}
			if err := fr.WriteData(id, true, []byte("GET /fake HTTP/1.1\r\n\r\n")); err != nil {
				t.Fatal(err)
			}
		}
		for _, b := range wire.Bytes() {
			h.feed([]byte{b}, down, func(m httpSummary) { got = append(got, m) })
			p.observe([]byte{b}, down)
		}
	}
	if len(got) != 4 || got[2].id != 3 || got[3].id != 1 || got[3].media != "application/json" || p.fields.Status != 200 || p.fields.Protocol != "HTTP/2" {
		t.Fatalf("%+v / %+v", got, p.fields)
	}
}

func TestObserverStopsAtInvalidFraming(t *testing.T) {
	for _, s := range []string{
		"POST / HTTP/1.1\r\nContent-Length: 4\r\nContent-Length: 5\r\n\r\n",
		"POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\nzz\r\n",
		http2.ClientPreface + "\x00\x00\x01\x09\x04\x00\x00\x00\x01\x80",
		http2.ClientPreface + "\x00\x00\x01\x01\x04\x00\x00\x00\x01\x80",
	} {
		var h httpObserver
		h.feed([]byte(s+"GET /fake HTTP/1.1\r\nHost: test.example\r\n\r\n"), false, func(m httpSummary) {
			if m.path == "/fake" {
				t.Error("reparsed body")
			}
		})
		if !h.stopped {
			t.Error("did not stop")
		}
	}
}
