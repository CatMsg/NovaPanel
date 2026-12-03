package api

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/network"
	"github.com/gin-gonic/gin"
)

func TestDatabaseUploadReadDeadlineOverridesServerReadTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/upload", func(c *gin.Context) {
		clearReadDeadline, ok := limitDatabaseUploadRequest(c)
		if !ok {
			return
		}
		defer clearReadDeadline()
		if _, err := io.Copy(io.Discard, c.Request.Body); err != nil {
			c.Status(http.StatusRequestTimeout)
			return
		}
		c.Status(http.StatusNoContent)
	})

	server := httptest.NewUnstartedServer(router)
	server.Config = network.NewHTTPServer(router)
	server.Config.ReadTimeout = 100 * time.Millisecond
	server.Start()
	defer server.Close()

	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("connect to test server: %v", err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "POST /upload HTTP/1.1\r\nHost: panel.test\r\nContent-Length: 2\r\nConnection: close\r\n\r\na"); err != nil {
		t.Fatalf("send partial upload: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if _, err := conn.Write([]byte("b")); err != nil {
		t.Fatalf("finish upload after the server-wide deadline: %v", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set response deadline: %v", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("read upload response: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("upload status = %d, want %d", response.StatusCode, http.StatusNoContent)
	}
}
