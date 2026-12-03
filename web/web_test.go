package web

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/service"
)

func TestDevelopmentServerForcesLoopbackForExplicitWildcard(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	if err := database.InitDB(filepath.Join(t.TempDir(), "web-listener.db")); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	settingService := &service.SettingService{}
	if _, err := settingService.GetAllSetting(); err != nil {
		t.Fatalf("initialize settings: %v", err)
	}

	settings := database.GetDB()
	if err := settings.Model(&model.Setting{}).Where("key = ?", "webListen").Update("value", "0.0.0.0").Error; err != nil {
		t.Fatalf("set wildcard listener: %v", err)
	}
	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve local port: %v", err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatalf("release reserved port: %v", err)
	}
	if err := settingService.SetPort(port); err != nil {
		t.Fatalf("set panel port: %v", err)
	}

	server := NewServer()
	server.settingService = service.SettingService{}
	if err := server.Start(); err != nil {
		t.Fatalf("start panel: %v", err)
	}
	t.Cleanup(func() { _ = server.Stop() })

	address, ok := server.listener.Addr().(*net.TCPAddr)
	if !ok || !address.IP.IsLoopback() {
		t.Fatalf("development listener = %v, want loopback", server.listener.Addr())
	}

	client := &http.Client{Timeout: 3 * time.Second}
	var response *http.Response
	var requestErr error
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		response, requestErr = client.Get(fmt.Sprintf("http://127.0.0.1:%d/app/login", port))
		if requestErr == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if requestErr != nil {
		t.Fatalf("request login page over loopback: %v", requestErr)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login page status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	pageBody, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read login page: %v", err)
	}
	firstNonce := assertPanelScriptNonce(t, response.Header, string(pageBody))

	postLogin, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/app/login", port), nil)
	if err != nil {
		t.Fatalf("create POST login-page request: %v", err)
	}
	postResponse, err := client.Do(postLogin)
	if err != nil {
		t.Fatalf("POST login page: %v", err)
	}
	_ = postResponse.Body.Close()
	if postResponse.StatusCode != http.StatusMethodNotAllowed || postResponse.Header.Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST login page status/Allow = %d/%q, want 405/GET, HEAD", postResponse.StatusCode, postResponse.Header.Get("Allow"))
	}

	apiMiss, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/app/api/unknown/nested", port))
	if err != nil {
		t.Fatalf("request unknown nested API path: %v", err)
	}
	_ = apiMiss.Body.Close()
	if apiMiss.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown nested API status = %d, want 404", apiMiss.StatusCode)
	}

	secondResponse, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/app/login", port))
	if err != nil {
		t.Fatalf("request login page a second time: %v", err)
	}
	secondBody, err := io.ReadAll(secondResponse.Body)
	_ = secondResponse.Body.Close()
	if err != nil {
		t.Fatalf("read second login page: %v", err)
	}
	if secondNonce := assertPanelScriptNonce(t, secondResponse.Header, string(secondBody)); secondNonce == firstNonce {
		t.Fatal("panel CSP nonce was reused across responses")
	}
}

func assertPanelScriptNonce(t *testing.T, headers http.Header, body string) string {
	t.Helper()
	const prefix = "script-src 'self' 'nonce-"
	policy := headers.Get("Content-Security-Policy")
	start := strings.Index(policy, prefix)
	if start < 0 {
		t.Fatalf("panel CSP does not restrict script sources: %q", policy)
	}
	start += len(prefix)
	end := strings.IndexByte(policy[start:], '\'')
	if end < 0 {
		t.Fatalf("panel CSP nonce directive is malformed: %q", policy)
	}
	nonce := policy[start : start+end]
	if nonce == "" || strings.Contains(policy, "script-src 'unsafe-inline'") {
		t.Fatalf("panel CSP nonce is empty or scripts remain unrestricted: %q", policy)
	}
	if got := strings.Count(body, `<script nonce="`+nonce+`">`); got != 2 {
		t.Fatalf("rendered HTML contains %d nonce-authorized inline scripts, want 2", got)
	}
	return nonce
}
