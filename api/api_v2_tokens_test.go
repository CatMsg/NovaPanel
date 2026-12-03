package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/service"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
)

func TestFindUsernameConcurrentAndExpiredTokenCleanup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &APIv2Handler{tokens: []TokenInMemory{
		{Token: "expired", Username: "old", Expiry: time.Now().Add(-time.Hour).Unix()},
		{Token: "valid", Username: "admin"},
	}}

	const readers = 32
	var waitGroup sync.WaitGroup
	waitGroup.Add(readers)
	for range readers {
		go func() {
			defer waitGroup.Done()
			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Request = httptest.NewRequest("GET", "/", nil)
			context.Request.Header.Set("Token", "valid")
			if username := handler.findUsername(context); username != "admin" {
				t.Errorf("username = %q, want admin", username)
			}
		}()
	}
	waitGroup.Wait()

	handler.tokensMu.Lock()
	defer handler.tokensMu.Unlock()
	if len(handler.tokens) != 1 || handler.tokens[0].Token != "valid" {
		t.Fatalf("unexpected token cache: %#v", handler.tokens)
	}
}

func TestCredentialResetRefreshesAPIv2TokenCache(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := database.InitDB(filepath.Join(t.TempDir(), "api-token-epoch.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	users := &service.UserService{}
	if err := users.UpdateFirstUser("admin", "initial-password"); err != nil {
		t.Fatalf("set initial credentials: %v", err)
	}
	token, err := users.AddToken("admin", 0, "test token")
	if err != nil {
		t.Fatalf("create API token: %v", err)
	}
	handler := &APIv2Handler{checkTokenEpoch: true}
	handler.ReloadTokens()
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest("GET", "/apiv2/status", nil)
	context.Request.Header.Set("Token", token)
	if username := handler.findUsername(context); username != "admin" {
		t.Fatalf("valid token username = %q, want admin", username)
	}

	// Simulate a credential reset from a separate process: the handler cache is
	// not explicitly reloaded, so it must observe the changed epoch itself.
	if err := (&service.UserService{}).UpdateFirstUser("admin", "reset-long-password"); err != nil {
		t.Fatalf("reset credentials: %v", err)
	}
	if username := handler.findUsername(context); username != "" {
		t.Fatalf("revoked token still authenticated as %q", username)
	}

	newToken, err := users.AddToken("admin", 0, "after reset")
	if err != nil {
		t.Fatalf("create token after reset: %v", err)
	}
	handler.ReloadTokens()
	context.Request.Header.Set("Token", newToken)
	if username := handler.findUsername(context); username != "admin" {
		t.Fatalf("new token username = %q, want admin", username)
	}
}

func TestLegacyAPITokenStillAuthenticatesAfterStartupHashMigration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dbPath := filepath.Join(t.TempDir(), "legacy-api-token-migration.db")
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	users := &service.UserService{}
	if err := users.UpdateFirstUser("legacy-admin", "legacy-password"); err != nil {
		t.Fatalf("set admin credentials: %v", err)
	}
	var admin model.User
	if err := database.GetDB().Where("username = ?", "legacy-admin").First(&admin).Error; err != nil {
		t.Fatalf("load admin: %v", err)
	}
	const legacyToken = "legacy-existing-api-token"
	if err := database.GetDB().Create(&model.Tokens{Token: legacyToken, UserId: admin.Id}).Error; err != nil {
		t.Fatalf("seed legacy plaintext API token: %v", err)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatalf("close database before migration: %v", err)
	}
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("reopen database and migrate token: %v", err)
	}
	handler := &APIv2Handler{checkTokenEpoch: true}
	handler.ReloadTokens()
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest(http.MethodGet, "/apiv2/status", nil)
	context.Request.Header.Set("Token", legacyToken)
	if username := handler.findUsername(context); username != "legacy-admin" {
		t.Fatalf("migrated legacy token authenticated as %q, want legacy-admin", username)
	}
	var stored model.Tokens
	if err := database.GetDB().Where("user_id = ?", admin.Id).First(&stored).Error; err != nil {
		t.Fatalf("load migrated database token: %v", err)
	}
	if stored.Token == legacyToken {
		t.Fatal("startup migration left the legacy API token in plaintext")
	}
	if err := database.CloseDB(); err != nil {
		t.Fatalf("close migrated database: %v", err)
	}
}

func TestTokenManagementRoutesRefreshAPIv2AndMaskStoredSecret(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "")
	if err := database.InitDB(filepath.Join(t.TempDir(), "api-token-routes.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	if err := (&service.UserService{}).UpdateFirstUser("token-admin", "synthetic-password"); err != nil {
		t.Fatalf("seed admin: %v", err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions(SessionCookieName, cookie.NewStore([]byte("synthetic-token-route-key"))))
	apiV2 := NewAPIv2Handler(router.Group("/apiv2"))
	NewAPIHandler(router.Group("/api"), apiV2)

	login := httptest.NewRequest(http.MethodPost, "http://panel.example/api/login", strings.NewReader(`{"user":"token-admin","pass":"synthetic-password"}`))
	login.Header.Set("Content-Type", "application/json")
	login.Header.Set("Origin", "http://panel.example")
	loginRecorder := httptest.NewRecorder()
	router.ServeHTTP(loginRecorder, login)
	var loginResult Msg
	if err := json.Unmarshal(loginRecorder.Body.Bytes(), &loginResult); err != nil || !loginResult.Success {
		t.Fatalf("admin login failed: status=%d body=%s err=%v", loginRecorder.Code, loginRecorder.Body.String(), err)
	}
	loginCookies := loginRecorder.Result().Cookies()
	if len(loginCookies) != 1 {
		t.Fatalf("login returned %d cookies, want one", len(loginCookies))
	}

	postForm := func(path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "http://panel.example/api/"+path, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", "http://panel.example")
		request.AddCookie(loginCookies[0])
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	addRecorder := postForm("addToken", url.Values{"expiry": {"0"}, "desc": {"route regression"}})
	var added struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
		Obj     string `json:"obj"`
	}
	if err := json.Unmarshal(addRecorder.Body.Bytes(), &added); err != nil || !added.Success || added.Obj == "" {
		t.Fatalf("add token failed: status=%d body=%s err=%v", addRecorder.Code, addRecorder.Body.String(), err)
	}

	probeToken := func(token string) Msg {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "http://panel.example/apiv2/__token_probe__", nil)
		request.Header.Set("Token", token)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var result Msg
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode token probe: %s err=%v", recorder.Body.String(), err)
		}
		return result
	}
	if result := probeToken(added.Obj); result.Success || !strings.Contains(result.Msg, "__token_probe__") || strings.Contains(result.Msg, "invalid token") {
		t.Fatalf("new token was not immediately loaded by APIv2: %#v", result)
	}

	listRequest := httptest.NewRequest(http.MethodGet, "http://panel.example/api/tokens", nil)
	listRequest.AddCookie(loginCookies[0])
	listRecorder := httptest.NewRecorder()
	router.ServeHTTP(listRecorder, listRequest)
	var listed struct {
		Success bool `json:"success"`
		Obj     []struct {
			Id    uint   `json:"id"`
			Token string `json:"token"`
		} `json:"obj"`
	}
	if err := json.Unmarshal(listRecorder.Body.Bytes(), &listed); err != nil || !listed.Success || len(listed.Obj) != 1 {
		t.Fatalf("list tokens failed: status=%d body=%s err=%v", listRecorder.Code, listRecorder.Body.String(), err)
	}
	if listed.Obj[0].Id == 0 || listed.Obj[0].Token != "****" || listed.Obj[0].Token == added.Obj {
		t.Fatalf("token listing leaked or omitted metadata: %#v", listed.Obj[0])
	}

	deleteRecorder := postForm("deleteToken", url.Values{"id": {strconv.FormatUint(uint64(listed.Obj[0].Id), 10)}})
	var deleted Msg
	if err := json.Unmarshal(deleteRecorder.Body.Bytes(), &deleted); err != nil || !deleted.Success {
		t.Fatalf("delete token failed: status=%d body=%s err=%v", deleteRecorder.Code, deleteRecorder.Body.String(), err)
	}
	if result := probeToken(added.Obj); result.Success || !strings.Contains(result.Msg, "invalid token") {
		t.Fatalf("deleted token remained valid in APIv2: %#v", result)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatalf("close test database: %v", err)
	}
}

func TestAPIv2TokenRejectsCorruptAuthEpoch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := database.InitDB(filepath.Join(t.TempDir(), "api-token-corrupt-epoch.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	users := &service.UserService{}
	if err := users.UpdateFirstUser("admin", "initial-password"); err != nil {
		t.Fatalf("set credentials: %v", err)
	}
	token, err := users.AddToken("admin", 0, "test token")
	if err != nil {
		t.Fatalf("create API token: %v", err)
	}
	handler := &APIv2Handler{checkTokenEpoch: true}
	handler.ReloadTokens()
	if err := database.GetDB().Model(&model.Setting{}).
		Where("key = ?", database.AuthSessionEpochSettingKey).
		Update("value", "corrupt").Error; err != nil {
		t.Fatalf("corrupt auth epoch fixture: %v", err)
	}
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest("GET", "/apiv2/status", nil)
	context.Request.Header.Set("Token", token)
	if username := handler.findUsername(context); username != "" {
		t.Fatalf("token authenticated with corrupt epoch as %q", username)
	}
	handler.tokensMu.Lock()
	defer handler.tokensMu.Unlock()
	if len(handler.tokens) != 0 {
		t.Fatalf("token cache was not cleared on epoch error: %#v", handler.tokens)
	}
}

func TestTokenExpiryBoundary(t *testing.T) {
	for _, test := range []struct {
		name   string
		expiry int64
		now    int64
		want   bool
	}{
		{name: "no expiry", expiry: 0, now: 100, want: false},
		{name: "not yet expired", expiry: 101, now: 100, want: false},
		{name: "expires at current second", expiry: 100, now: 100, want: true},
		{name: "expired earlier", expiry: 99, now: 100, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := tokenExpired(test.expiry, test.now); got != test.want {
				t.Fatalf("tokenExpired(%d, %d) = %t, want %t", test.expiry, test.now, got, test.want)
			}
		})
	}
}

func TestAPITokenMatchingRequiresExactValue(t *testing.T) {
	for _, test := range []struct {
		stored    string
		candidate string
		want      bool
	}{
		{stored: "synthetic-token", candidate: "synthetic-token", want: true},
		{stored: "synthetic-token", candidate: "synthetic-toke"},
		{stored: "synthetic-token", candidate: "synthetic-token-extra"},
		{stored: "synthetic-token", candidate: "prefix-synthetic-token"},
		{stored: "synthetic-token", candidate: ""},
		{stored: "", candidate: ""},
		{stored: " ", candidate: " ", want: false},
		{stored: "synthetic-token", candidate: "   ", want: false},
	} {
		if got := apiTokenMatches(test.stored, test.candidate); got != test.want {
			t.Errorf("apiTokenMatches(%q, %q) = %t, want %t", test.stored, test.candidate, got, test.want)
		}
	}
}

func TestReloadTokensFailsClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, test := range []struct {
		name string
		load func() ([]byte, error)
	}{
		{name: "database error", load: func() ([]byte, error) { return nil, errors.New("database unavailable") }},
		{name: "malformed token data", load: func() ([]byte, error) { return []byte("{"), nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := &APIv2Handler{tokens: []TokenInMemory{{Token: "old-token", Username: "admin"}}}
			handler.reloadTokens(test.load)

			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Request = httptest.NewRequest("GET", "/", nil)
			context.Request.Header.Set("Token", "old-token")
			if username := handler.findUsername(context); username != "" {
				t.Fatalf("stale token still authenticated as %q", username)
			}
		})
	}
}

func TestAPIv2TokenCannotDownloadDatabaseBackup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &APIv2Handler{tokens: []TokenInMemory{{Token: "synthetic-token", Username: "admin"}}}
	router := gin.New()
	handler.initRouter(router.Group("/apiv2"))

	for _, test := range []struct {
		token       string
		wantMessage string
	}{
		{token: "", wantMessage: "invalid token"},
		{token: "synthetic-token", wantMessage: "getdb"},
	} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest("GET", "/apiv2/getdb", nil)
		if test.token != "" {
			request.Header.Set("Token", test.token)
		}
		router.ServeHTTP(recorder, request)
		if recorder.Header().Get("Content-Disposition") != "" {
			t.Fatalf("token %q unexpectedly received a database attachment", test.token)
		}
		var message Msg
		if err := json.Unmarshal(recorder.Body.Bytes(), &message); err != nil {
			t.Fatalf("token %q response is not JSON: %s", test.token, recorder.Body.String())
		}
		if message.Success || !strings.Contains(message.Msg, test.wantMessage) {
			t.Fatalf("token %q response = %#v, want message containing %q", test.token, message, test.wantMessage)
		}
	}
}

func TestAPIv2TokenCannotImportDatabase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &APIv2Handler{tokens: []TokenInMemory{{Token: "synthetic-token", Username: "admin"}}}
	router := gin.New()
	handler.initRouter(router.Group("/apiv2"))

	request := httptest.NewRequest("POST", "/apiv2/importdb", nil)
	request.Header.Set("Token", "synthetic-token")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	var message Msg
	if err := json.Unmarshal(recorder.Body.Bytes(), &message); err != nil {
		t.Fatalf("response is not JSON: %s", recorder.Body.String())
	}
	if message.Success || !strings.Contains(message.Msg, "unknown action:") || !strings.Contains(message.Msg, "importdb") {
		t.Fatalf("APIv2 importdb response = %#v, want an unsupported-action error", message)
	}
}

func TestAPIv2FleetInboundCapabilitiesRouteUsesTokenAndLocalState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := database.InitDB(filepath.Join(t.TempDir(), "fleet-inbound-capabilities.db")); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	settings := &service.SettingService{}
	if _, err := settings.GetAllSetting(); err != nil {
		t.Fatalf("initialize default settings: %v", err)
	}
	if err := settings.SetSubDomain("subscription.example"); err != nil {
		t.Fatalf("set subscription domain: %v", err)
	}

	handler := &APIv2Handler{tokens: []TokenInMemory{{Token: "synthetic-fleet-token", Username: "admin"}}}
	router := gin.New()
	handler.initRouter(router.Group("/apiv2"))
	unauthenticated := httptest.NewRecorder()
	router.ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodGet, "http://panel.example/apiv2/fleet-inbound-capabilities", nil))
	var rejection Msg
	if err := json.Unmarshal(unauthenticated.Body.Bytes(), &rejection); err != nil {
		t.Fatalf("decode unauthenticated response: %v: %s", err, unauthenticated.Body.String())
	}
	if rejection.Success || !strings.Contains(rejection.Msg, "invalid token") {
		t.Fatalf("unauthenticated response = %#v, want invalid-token error", rejection)
	}

	request := httptest.NewRequest(http.MethodGet, "http://panel.example/apiv2/fleet-inbound-capabilities", nil)
	request.Header.Set("Token", "synthetic-fleet-token")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	var response struct {
		Success bool                             `json:"success"`
		Msg     string                           `json:"msg"`
		Obj     service.FleetInboundCapabilities `json:"obj"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode capabilities response: %v: %s", err, recorder.Body.String())
	}
	if !response.Success {
		t.Fatalf("capabilities request failed: %s", response.Msg)
	}
	if response.Obj.Hostname != "panel.example" || response.Obj.SubscriptionHost != "subscription.example" {
		t.Fatalf("hostname fields = %q/%q, want panel.example/subscription.example", response.Obj.Hostname, response.Obj.SubscriptionHost)
	}
	if !response.Obj.TLSProfileDetails || len(response.Obj.TLSProfiles) != 0 || len(response.Obj.Inbounds) != 0 {
		t.Fatalf("unexpected empty-database capabilities: %+v", response.Obj)
	}
}
