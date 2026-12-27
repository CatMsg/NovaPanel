package core

import (
	"io"
	"net"
	"testing"
	"time"
)

func TestConnTrackerSessionTrafficAndClose(t *testing.T) {
	tracker := NewConnTracker()
	client, peer := net.Pipe()
	defer peer.Close()

	info := &ConnectionInfo{
		ID: "session-1", Conn: client, Inbound: "test-in", Outbound: "direct",
		User: "alice", Type: "tcp", Destination: "example.com:443", StartedAt: time.Now(),
	}
	tracker.trackConnection(info.ID, info)
	wrapped := tracker.createWrappedConn(client, info.ID)

	go func() { _, _ = peer.Write([]byte("down")) }()
	buffer := make([]byte, 4)
	if _, err := io.ReadFull(wrapped, buffer); err != nil {
		t.Fatal(err)
	}
	readDone := make(chan struct{})
	go func() {
		_, _ = io.ReadFull(peer, make([]byte, 2))
		close(readDone)
	}()
	if _, err := wrapped.Write([]byte("up")); err != nil {
		t.Fatal(err)
	}
	<-readDone

	sessions := tracker.Sessions()
	if len(sessions) != 1 {
		t.Fatalf("expected one session, got %d", len(sessions))
	}
	if sessions[0].Upload != 4 || sessions[0].Download != 2 {
		t.Fatalf("unexpected traffic counters: upload=%d download=%d", sessions[0].Upload, sessions[0].Download)
	}

	closed := make(chan bool, 1)
	go func() { closed <- tracker.CloseSession(info.ID) }()
	select {
	case ok := <-closed:
		if !ok {
			t.Fatal("session was not closed")
		}
	case <-time.After(time.Second):
		t.Fatal("closing a wrapped session deadlocked")
	}
	if len(tracker.Sessions()) != 0 {
		t.Fatal("closed session remained tracked")
	}
}

func TestConnTrackerResetDoesNotDeadlock(t *testing.T) {
	tracker := NewConnTracker()
	client, peer := net.Pipe()
	defer peer.Close()
	info := &ConnectionInfo{ID: "session-1", Conn: client, Inbound: "test-in", StartedAt: time.Now()}
	tracker.trackConnection(info.ID, info)
	wrapped := tracker.createWrappedConn(client, info.ID)
	info.Conn = wrapped

	done := make(chan struct{})
	go func() {
		tracker.Reset()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("tracker reset deadlocked")
	}
}

func TestNormalizeTrackedSourceForMieruBridge(t *testing.T) {
	SetMieruBridgeInboundTag("mieru-main")
	t.Cleanup(func() { SetMieruBridgeInboundTag("") })

	tests := []struct {
		name    string
		inbound string
		source  string
		want    string
	}{
		{name: "mieru ipv4 loopback", inbound: "mieru-main", source: "127.0.0.1:51000", want: ""},
		{name: "mieru ipv6 loopback", inbound: "mieru-main", source: "[::1]:51000", want: ""},
		{name: "mieru mapped loopback", inbound: "mieru-main", source: "[::ffff:127.0.0.1]:51000", want: ""},
		{name: "mieru public source", inbound: "mieru-main", source: "203.0.113.8:51000", want: "203.0.113.8:51000"},
		{name: "ordinary socks loopback", inbound: "socks-in", source: "127.0.0.1:51000", want: "127.0.0.1:51000"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeTrackedSource(tt.inbound, tt.source); got != tt.want {
				t.Fatalf("normalizeTrackedSource(%q, %q) = %q, want %q", tt.inbound, tt.source, got, tt.want)
			}
		})
	}
}

// Simulate the peer receiving the response and closing before Write returns.
type delayedResponseConn struct {
	net.Conn
	sent   chan struct{}
	resume chan struct{}
}

func (c *delayedResponseConn) Write(p []byte) (int, error) {
	close(c.sent)
	<-c.resume
	return len(p), nil
}
func (c *delayedResponseConn) Read([]byte) (int, error) { return 0, io.EOF }

func TestConnTrackerSessionEOFWhileWriting(t *testing.T) {
	c := NewConnTracker()
	socket := &delayedResponseConn{sent: make(chan struct{}), resume: make(chan struct{})}
	info := &ConnectionInfo{ID: "delayed", Conn: socket}
	c.trackConnection(info.ID, info)
	w := c.createWrappedConn(socket, info.ID)
	w.probe = &activityProbe{}
	w.probe.observe([]byte("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n"), false)
	payload := []byte("HTTP/1.1 202 Accepted\r\nContent-Length: 0\r\n\r\n")
	done := make(chan error, 1)
	go func() { _, err := w.Write(payload); done <- err }()
	<-socket.sent
	_, err := w.Read(make([]byte, 1))
	pending := c.connections[info.ID] != nil
	close(socket.resume)
	writeErr := <-done
	if err != io.EOF || writeErr != nil || !pending || c.connections[info.ID] != nil || info.Download.Load() != uint64(len(payload)) || w.probe.fields.Status != 202 {
		t.Fatalf("pending=%v downloaded=%d status=%d read=%v write=%v", pending, info.Download.Load(), w.probe.fields.Status, err, writeErr)
	}
}
