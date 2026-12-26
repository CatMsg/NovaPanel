package web

import (
	"net"
	"net/http"
	"testing"
)

func TestStopBeforeServeReleasesPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	server := NewServer()
	server.httpServer = &http.Server{}
	server.listener = l
	if err = server.Stop(); err != nil {
		t.Fatal(err)
	}
	next, err := net.Listen("tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("could not rebind before Serve: %v", err)
	}
	next.Close()
}
