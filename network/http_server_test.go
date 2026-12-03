package network

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPServerConfigBoundsRequestBodyReads(t *testing.T) {
	server := NewHTTPServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	if server.ReadTimeout != 2*time.Minute {
		t.Fatalf("ReadTimeout = %s, want 2m", server.ReadTimeout)
	}
}

func TestHTTPServerRejectsSlowRequestBody(t *testing.T) {
	handler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if _, err := io.Copy(io.Discard, request.Body); err != nil {
			writer.WriteHeader(http.StatusRequestTimeout)
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewUnstartedServer(handler)
	server.Config = NewHTTPServer(handler)
	server.Config.ReadTimeout = 100 * time.Millisecond
	server.Start()
	defer server.Close()

	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("connect to test server: %v", err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: panel.test\r\nContent-Length: 2\r\nConnection: close\r\n\r\na"); err != nil {
		t.Fatalf("send partial request: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if _, err := conn.Write([]byte("b")); err != nil {
		t.Fatalf("send remaining request body: %v", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set response deadline: %v", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("read slow-body response: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("slow-body status = %d, want %d", response.StatusCode, http.StatusRequestTimeout)
	}
}

func TestHTTPServerRejectsOversizedHeaders(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	server.Config = NewHTTPServer(server.Config.Handler)
	server.Start()
	defer server.Close()

	request, err := http.NewRequest(http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	request.Header.Set("X-Oversized", strings.Repeat("a", maxHTTPHeaderBytes+(8<<10)))

	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("send oversized-header request: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusRequestHeaderFieldsTooLarge)
	}
}

func TestServerTLSConfigRequiresTLS12(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	if len(server.TLS.Certificates) == 0 {
		t.Fatal("test server has no certificate")
	}
	config := NewServerTLSConfig(server.TLS.Certificates[0])
	if config.MinVersion != tls.VersionTLS12 {
		t.Fatalf("minimum TLS version = %d, want TLS 1.2 (%d)", config.MinVersion, tls.VersionTLS12)
	}
}
