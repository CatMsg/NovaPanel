package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/service"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
)

func TestLoginAndLogoutThroughAPI(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "")
	if err := database.InitDB(filepath.Join(t.TempDir(), "login-flow.db")); err != nil {
		t.Fatal(err)
	}
	if err := (&service.UserService{}).UpdateFirstUser("test-admin", "synthetic-password"); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions(SessionCookieName, cookie.NewStore([]byte("synthetic-login-flow-key"))))
	NewAPIHandler(router.Group("/api"), nil)

	login := httptest.NewRequest(http.MethodPost, "http://panel.example/api/login", strings.NewReader(`{"user":"test-admin","pass":"synthetic-password"}`))
	login.Header.Set("Content-Type", "application/json")
	login.Header.Set("Origin", "http://panel.example")
	loginRecorder := httptest.NewRecorder()
	router.ServeHTTP(loginRecorder, login)
	var loginResult Msg
	if err := json.Unmarshal(loginRecorder.Body.Bytes(), &loginResult); err != nil || !loginResult.Success {
		t.Fatalf("login failed: status=%d body=%s err=%v", loginRecorder.Code, loginRecorder.Body.String(), err)
	}
	cookies := loginRecorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected session cookie, got %d", len(cookies))
	}
	secondLogin := httptest.NewRequest(http.MethodPost, "http://panel.example/api/login", strings.NewReader(`{"user":"test-admin","pass":"synthetic-password"}`))
	secondLogin.Header.Set("Content-Type", "application/json")
	secondLogin.Header.Set("Origin", "http://panel.example")
	secondRecorder := httptest.NewRecorder()
	router.ServeHTTP(secondRecorder, secondLogin)
	secondCookies := secondRecorder.Result().Cookies()
	if len(secondCookies) != 1 {
		t.Fatalf("expected second session cookie, got %d", len(secondCookies))
	}
	if cookies[0].Value == secondCookies[0].Value {
		t.Fatal("independent logins should receive distinct session cookies")
	}
	requestUsers := func(cookie *http.Cookie) Msg {
		request := httptest.NewRequest(http.MethodGet, "http://panel.example/api/users", nil)
		request.Header.Set("X-Requested-With", "XMLHttpRequest")
		if cookie != nil {
			request.AddCookie(cookie)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var result Msg
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode users response: %v", err)
		}
		return result
	}
	if result := requestUsers(cookies[0]); !result.Success {
		t.Fatalf("authenticated request rejected: %#v", result)
	}
	foreignLogout := httptest.NewRequest(http.MethodPost, "http://panel.example/api/logout", nil)
	foreignLogout.Header.Set("Origin", "https://other.example")
	foreignLogout.AddCookie(cookies[0])
	foreignRecorder := httptest.NewRecorder()
	router.ServeHTTP(foreignRecorder, foreignLogout)
	if foreignRecorder.Code != http.StatusForbidden || !requestUsers(cookies[0]).Success {
		t.Fatal("cross-origin logout should be blocked without clearing the session")
	}
	logout := httptest.NewRequest(http.MethodPost, "http://panel.example/api/logout", nil)
	logout.Header.Set("Origin", "http://panel.example")
	logout.AddCookie(cookies[0])
	logoutRecorder := httptest.NewRecorder()
	router.ServeHTTP(logoutRecorder, logout)
	var logoutResult Msg
	if err := json.Unmarshal(logoutRecorder.Body.Bytes(), &logoutResult); err != nil || !logoutResult.Success {
		t.Fatalf("logout failed: status=%d body=%s err=%v", logoutRecorder.Code, logoutRecorder.Body.String(), err)
	}
	cleared := logoutRecorder.Result().Cookies()
	if len(cleared) != 1 || cleared[0].MaxAge >= 0 {
		t.Fatalf("session cookie was not cleared: %#v", cleared)
	}
	if result := requestUsers(nil); result.Success || result.Msg != "Invalid login" {
		t.Fatalf("logged-out request should be denied: %#v", result)
	}
	if result := requestUsers(secondCookies[0]); !result.Success {
		t.Fatalf("logout should not invalidate another device: %#v", result)
	}
	if result := requestUsers(cookies[0]); result.Success {
		t.Fatal("a copied pre-logout cookie remained valid after logout")
	}
	if err := (&service.SettingService{}).ResetSettings(); err != nil {
		t.Fatal(err)
	}
	if result := requestUsers(cookies[0]); result.Success {
		t.Fatal("settings reset restored a revoked session")
	}
	if result := requestUsers(secondCookies[0]); !result.Success {
		t.Fatal("settings reset invalidated a different session")
	}
	if err := database.CloseDB(); err != nil {
		t.Fatal(err)
	}
	unavailable := httptest.NewRequest(http.MethodGet, "http://panel.example/api/users", nil)
	unavailable.AddCookie(secondCookies[0])
	unavailableRecorder := httptest.NewRecorder()
	router.ServeHTTP(unavailableRecorder, unavailable)
	if unavailableRecorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("database failure should deny session validation, got %d", unavailableRecorder.Code)
	}
}

func TestSessionActiveRequiresUnexpiredServerLifetime(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "session-expiry.db")); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions(SessionCookieName, cookie.NewStore([]byte("synthetic-session-expiry-key"))))
	router.GET("/seed/:kind", func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set(loginUser, "admin")
		session.Set(loginSessionEpoch, strconv.FormatUint(initialSessionEpoch, 10))
		session.Set(loginSessionID, strings.Repeat("a", 64))
		switch c.Param("kind") {
		case "valid":
			session.Set(loginSessionExpires, strconv.FormatInt(sessionExpiryUnix(0, time.Now()), 10))
		case "expired":
			session.Set(loginSessionExpires, strconv.FormatInt(time.Now().Unix()-1, 10))
		case "malformed":
			session.Set(loginSessionExpires, "not-a-timestamp")
		}
		session.Options(sessionOptions(c))
		if err := session.Save(); err != nil {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
	router.GET("/check", func(c *gin.Context) {
		active, err := SessionActive(c)
		if err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		if !active {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Status(http.StatusNoContent)
	})

	for _, test := range []struct {
		kind       string
		wantStatus int
	}{
		{kind: "valid", wantStatus: http.StatusNoContent},
		{kind: "expired", wantStatus: http.StatusUnauthorized},
		{kind: "malformed", wantStatus: http.StatusUnauthorized},
		{kind: "missing", wantStatus: http.StatusUnauthorized},
	} {
		t.Run(test.kind, func(t *testing.T) {
			seed := httptest.NewRecorder()
			router.ServeHTTP(seed, httptest.NewRequest(http.MethodGet, "http://panel.example/seed/"+test.kind, nil))
			if seed.Code != http.StatusNoContent {
				t.Fatalf("seed session status = %d", seed.Code)
			}
			cookies := seed.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("seed session returned %d cookies", len(cookies))
			}
			request := httptest.NewRequest(http.MethodGet, "http://panel.example/check", nil)
			request.AddCookie(cookies[0])
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			if recorder.Code != test.wantStatus {
				t.Fatalf("session status = %d, want %d", recorder.Code, test.wantStatus)
			}
		})
	}
}

func TestLogoutRetainsRevocationForConfiguredSessionLifetime(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "long-session-logout.db")); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions(SessionCookieName, cookie.NewStore([]byte("synthetic-long-session-logout-key"))))
	router.GET("/seed", func(c *gin.Context) {
		if err := SetLoginUser(c, "admin", 90*24*60, initialSessionEpoch); err != nil {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
	NewAPIHandler(router.Group("/api"), nil)

	seed := httptest.NewRecorder()
	router.ServeHTTP(seed, httptest.NewRequest(http.MethodGet, "http://panel.example/seed", nil))
	cookies := seed.Result().Cookies()
	if seed.Code != http.StatusNoContent || len(cookies) != 1 {
		t.Fatalf("seed long-lived session: status=%d cookies=%d", seed.Code, len(cookies))
	}
	logout := httptest.NewRequest(http.MethodPost, "http://panel.example/api/logout", nil)
	logout.Header.Set("Origin", "http://panel.example")
	logout.AddCookie(cookies[0])
	logoutRecorder := httptest.NewRecorder()
	router.ServeHTTP(logoutRecorder, logout)
	if logoutRecorder.Code != http.StatusOK {
		t.Fatalf("logout status = %d, body=%s", logoutRecorder.Code, logoutRecorder.Body.String())
	}

	var storedExpiry string
	if err := database.GetDB().Raw("SELECT value FROM settings WHERE key LIKE ?", database.SessionRevocationPrefix+"%").Row().Scan(&storedExpiry); err != nil {
		t.Fatal(err)
	}
	expiresAt, err := strconv.ParseInt(strings.TrimPrefix(storedExpiry, "expires:"), 10, 64)
	if err != nil || expiresAt <= time.Now().Unix()+45*24*60*60 {
		t.Fatalf("logout revocation expiry = %q, err=%v; expected to cover a 90-day session", storedExpiry, err)
	}
}

func TestSessionExpiryUnixUsesConfiguredLifetime(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	if got, want := sessionExpiryUnix(0, now), now.Unix()+database.DefaultSessionLifetimeSeconds; got != want {
		t.Fatalf("default session expiry = %d, want %d", got, want)
	}
	if got, want := sessionExpiryUnix(90*24*60, now), now.Unix()+90*24*60*60; got != want {
		t.Fatalf("configured session expiry = %d, want %d", got, want)
	}
	maxInt64 := int64(^uint64(0) >> 1)
	if got := sessionExpiryUnix(int(^uint(0)>>1), now); got != maxInt64 {
		t.Fatalf("overflowing session expiry = %d, want saturated %d", got, maxInt64)
	}
}

func TestCredentialChangeInvalidatesExistingSessionCookie(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "")
	if err := database.InitDB(filepath.Join(t.TempDir(), "session-epoch.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	gin.SetMode(gin.TestMode)
	userService := &service.UserService{}
	if epoch, err := userService.GetAuthSessionEpoch(); err != nil || epoch != initialSessionEpoch {
		t.Fatalf("initial auth session epoch = %d, err=%v", epoch, err)
	}

	router := gin.New()
	router.Use(sessions.Sessions(SessionCookieName, cookie.NewStore([]byte("synthetic-session-epoch-key"))))
	router.GET("/seed-legacy-session", func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set(loginUser, "admin")
		session.Set(loginSessionExpires, strconv.FormatInt(sessionExpiryUnix(0, time.Now()), 10))
		session.Options(sessionOptions(c))
		if err := session.Save(); err != nil {
			c.AbortWithError(http.StatusInternalServerError, err)
			return
		}
		c.Status(http.StatusNoContent)
	})
	router.GET("/seed-current-session", func(c *gin.Context) {
		epoch, err := userService.GetAuthSessionEpoch()
		if err != nil {
			c.AbortWithError(http.StatusInternalServerError, err)
			return
		}
		if err := SetLoginUser(c, "admin", 0, epoch); err != nil {
			c.AbortWithError(http.StatusInternalServerError, err)
			return
		}
		c.Status(http.StatusNoContent)
	})
	NewAPIHandler(router.Group("/api"), nil)

	seedRecorder := httptest.NewRecorder()
	seedRequest := httptest.NewRequest(http.MethodGet, "http://panel.example/seed-legacy-session", nil)
	router.ServeHTTP(seedRecorder, seedRequest)
	if seedRecorder.Code != http.StatusNoContent {
		t.Fatalf("seed legacy session status = %d", seedRecorder.Code)
	}
	cookies := seedRecorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected one session cookie, got %d", len(cookies))
	}

	callUsers := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "http://panel.example/api/users", nil)
		request.AddCookie(cookies[0])
		request.Header.Set("X-Requested-With", "XMLHttpRequest")
		router.ServeHTTP(recorder, request)
		return recorder
	}
	var beforeChange Msg
	if recorder := callUsers(); json.Unmarshal(recorder.Body.Bytes(), &beforeChange) != nil || !beforeChange.Success {
		t.Fatalf("legacy session should remain valid before credential change: %s", recorder.Body.String())
	}

	if err := userService.UpdateFirstUser("admin", "replacement-password"); err != nil {
		t.Fatalf("reset administrator password: %v", err)
	}
	if epoch, err := userService.GetAuthSessionEpoch(); err != nil || epoch != initialSessionEpoch+1 {
		t.Fatalf("auth session epoch after reset = %d, err=%v", epoch, err)
	}
	if err := (&service.SettingService{}).ResetSettings(); err != nil {
		t.Fatalf("reset settings after credential change: %v", err)
	}

	afterChange := callUsers()
	var denied Msg
	if json.Unmarshal(afterChange.Body.Bytes(), &denied) != nil || denied.Success || denied.Msg != "Invalid login" {
		t.Fatalf("old session remained valid after credential reset: %s", afterChange.Body.String())
	}
	var cleared bool
	for _, responseCookie := range afterChange.Result().Cookies() {
		if responseCookie.Name == cookies[0].Name && responseCookie.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("stale login cookie was not cleared")
	}

	currentSessionRecorder := httptest.NewRecorder()
	currentSessionRequest := httptest.NewRequest(http.MethodGet, "http://panel.example/seed-current-session", nil)
	router.ServeHTTP(currentSessionRecorder, currentSessionRequest)
	currentCookies := currentSessionRecorder.Result().Cookies()
	if currentSessionRecorder.Code != http.StatusNoContent || len(currentCookies) != 1 {
		t.Fatalf("create current session: status=%d cookies=%d", currentSessionRecorder.Code, len(currentCookies))
	}
	currentRequest := httptest.NewRequest(http.MethodGet, "http://panel.example/api/users", nil)
	currentRequest.AddCookie(currentCookies[0])
	currentRequest.Header.Set("X-Requested-With", "XMLHttpRequest")
	currentRecorder := httptest.NewRecorder()
	router.ServeHTTP(currentRecorder, currentRequest)
	var currentMsg Msg
	if json.Unmarshal(currentRecorder.Body.Bytes(), &currentMsg) != nil || !currentMsg.Success {
		t.Fatalf("new-epoch session was rejected: %s", currentRecorder.Body.String())
	}
}

func TestLegacySessionLogoutRevokesExactCookie(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "legacy-logout.db")); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions(SessionCookieName, cookie.NewStore([]byte("synthetic-legacy-logout-key"))))
	router.GET("/seed", func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set(loginUser, "admin")
		if err := session.Save(); err != nil {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
	NewAPIHandler(router.Group("/api"), nil)
	seed := httptest.NewRecorder()
	router.ServeHTTP(seed, httptest.NewRequest(http.MethodGet, "http://panel.example/seed", nil))
	cookies := seed.Result().Cookies()
	if seed.Code != http.StatusNoContent || len(cookies) != 1 {
		t.Fatalf("failed to seed legacy session: %d", seed.Code)
	}
	logout := httptest.NewRequest(http.MethodPost, "http://panel.example/api/logout", nil)
	logout.Header.Set("Origin", "http://panel.example")
	logout.AddCookie(cookies[0])
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, logout)
	var result Msg
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || !result.Success {
		t.Fatalf("legacy logout failed: %s", recorder.Body.String())
	}
	request := httptest.NewRequest(http.MethodGet, "http://panel.example/api/users", nil)
	request.Header.Set("X-Requested-With", "XMLHttpRequest")
	request.AddCookie(cookies[0])
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || result.Success || result.Msg != "Invalid login" {
		t.Fatalf("revoked legacy cookie accepted: %s", recorder.Body.String())
	}
}

func TestChangePassThroughAPIRevokesOldSessionAndAllowsNewCredentials(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "")
	if err := database.InitDB(filepath.Join(t.TempDir(), "change-pass-api.db")); err != nil {
		t.Fatal(err)
	}
	userService := &service.UserService{}
	if err := userService.UpdateFirstUser("first-admin", "first-long-password"); err != nil {
		t.Fatalf("seed administrator: %v", err)
	}
	user, err := userService.GetFirstUser()
	if err != nil {
		t.Fatalf("load administrator: %v", err)
	}
	beforeEpoch, err := userService.GetAuthSessionEpoch()
	if err != nil {
		t.Fatalf("read initial session epoch: %v", err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions(SessionCookieName, cookie.NewStore([]byte("synthetic-change-pass-api-key"))))
	NewAPIHandler(router.Group("/api"), nil)

	login := func(username, password string) *http.Cookie {
		t.Helper()
		body := strings.NewReader(`{"user":"` + username + `","pass":"` + password + `"}`)
		request := httptest.NewRequest(http.MethodPost, "http://panel.example/api/login", body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", "http://panel.example")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var result Msg
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || !result.Success {
			t.Fatalf("login as %q failed: status=%d body=%s err=%v", username, recorder.Code, recorder.Body.String(), err)
		}
		cookies := recorder.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("login as %q returned %d cookies, want 1", username, len(cookies))
		}
		return cookies[0]
	}

	oldCookie := login("first-admin", "first-long-password")
	form := url.Values{
		"id":          {strconv.FormatUint(uint64(user.Id), 10)},
		"oldPass":     {"first-long-password"},
		"newUsername": {"renamed-admin"},
		"newPass":     {"replacement-password"},
	}
	shortForm := url.Values{
		"id":          {strconv.FormatUint(uint64(user.Id), 10)},
		"oldPass":     {"first-long-password"},
		"newUsername": {"renamed-admin"},
		"newPass":     {"short"},
	}
	shortChange := httptest.NewRequest(http.MethodPost, "http://panel.example/api/changePass", strings.NewReader(shortForm.Encode()))
	shortChange.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	shortChange.Header.Set("Origin", "http://panel.example")
	shortChange.AddCookie(oldCookie)
	shortChangeRecorder := httptest.NewRecorder()
	router.ServeHTTP(shortChangeRecorder, shortChange)
	var shortChangeResult Msg
	if err := json.Unmarshal(shortChangeRecorder.Body.Bytes(), &shortChangeResult); err != nil || shortChangeResult.Success {
		t.Fatalf("short password change was not rejected: status=%d body=%s err=%v", shortChangeRecorder.Code, shortChangeRecorder.Body.String(), err)
	}
	unchangedEpoch, err := userService.GetAuthSessionEpoch()
	if err != nil || unchangedEpoch != beforeEpoch {
		t.Fatalf("rejected password change rotated the session epoch: epoch=%d err=%v", unchangedEpoch, err)
	}
	stillActive := httptest.NewRequest(http.MethodGet, "http://panel.example/api/users", nil)
	stillActive.Header.Set("X-Requested-With", "XMLHttpRequest")
	stillActive.AddCookie(oldCookie)
	stillActiveRecorder := httptest.NewRecorder()
	router.ServeHTTP(stillActiveRecorder, stillActive)
	var stillActiveResult Msg
	if err := json.Unmarshal(stillActiveRecorder.Body.Bytes(), &stillActiveResult); err != nil || !stillActiveResult.Success {
		t.Fatalf("rejected password change invalidated the current session: body=%s err=%v", stillActiveRecorder.Body.String(), err)
	}

	change := httptest.NewRequest(http.MethodPost, "http://panel.example/api/changePass", strings.NewReader(form.Encode()))
	change.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	change.Header.Set("Origin", "http://panel.example")
	change.AddCookie(oldCookie)
	changeRecorder := httptest.NewRecorder()
	router.ServeHTTP(changeRecorder, change)
	var changeResult Msg
	if err := json.Unmarshal(changeRecorder.Body.Bytes(), &changeResult); err != nil || !changeResult.Success {
		t.Fatalf("change credentials failed: status=%d body=%s err=%v", changeRecorder.Code, changeRecorder.Body.String(), err)
	}

	afterEpoch, err := userService.GetAuthSessionEpoch()
	if err != nil || afterEpoch != beforeEpoch+1 {
		t.Fatalf("session epoch after credential change = %d, err=%v; want %d", afterEpoch, err, beforeEpoch+1)
	}
	oldSession := httptest.NewRequest(http.MethodGet, "http://panel.example/api/users", nil)
	oldSession.Header.Set("X-Requested-With", "XMLHttpRequest")
	oldSession.AddCookie(oldCookie)
	oldSessionRecorder := httptest.NewRecorder()
	router.ServeHTTP(oldSessionRecorder, oldSession)
	var oldSessionResult Msg
	if err := json.Unmarshal(oldSessionRecorder.Body.Bytes(), &oldSessionResult); err != nil || oldSessionResult.Success || oldSessionResult.Msg != "Invalid login" {
		t.Fatalf("pre-change session was not revoked: %s (err=%v)", oldSessionRecorder.Body.String(), err)
	}

	login("renamed-admin", "replacement-password")
	if err := database.CloseDB(); err != nil {
		t.Fatalf("close test database: %v", err)
	}
}

func TestLegacyDefaultAdminIsRestrictedUntilCredentialsAreChanged(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	if err := database.InitDB(filepath.Join(t.TempDir(), "restricted-default-admin.db")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "")
	user, err := (&service.UserService{}).GetFirstUser()
	if err != nil {
		t.Fatalf("load seeded default administrator: %v", err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions(SessionCookieName, cookie.NewStore([]byte("synthetic-default-credential-key"))))
	NewAPIHandler(router.Group("/api"), nil)

	login := func(username, password string) (*http.Cookie, Msg) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "http://panel.example/api/login", strings.NewReader(`{"user":"`+username+`","pass":"`+password+`"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", "http://panel.example")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var result Msg
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || !result.Success {
			t.Fatalf("login as %q failed: status=%d body=%s err=%v", username, recorder.Code, recorder.Body.String(), err)
		}
		cookies := recorder.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("login as %q returned %d cookies, want 1", username, len(cookies))
		}
		return cookies[0], result
	}

	oldCookie, loginResult := login("admin", "admin")
	status, ok := loginResult.Obj.(map[string]interface{})
	if !ok || status["required"] != true {
		t.Fatalf("default login did not require credential rotation: %#v", loginResult.Obj)
	}

	checkStatus := func(cookie *http.Cookie) Msg {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "http://panel.example/api/checkLogin", nil)
		request.Header.Set("X-Requested-With", "XMLHttpRequest")
		request.AddCookie(cookie)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var result Msg
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || !result.Success {
			t.Fatalf("checkLogin failed: status=%d body=%s err=%v", recorder.Code, recorder.Body.String(), err)
		}
		return result
	}
	statusResult := checkStatus(oldCookie)
	status, ok = statusResult.Obj.(map[string]interface{})
	if !ok || status["required"] != true || status["username"] != "admin" {
		t.Fatalf("limited session did not expose rotation state: %#v", statusResult.Obj)
	}

	blocked := httptest.NewRequest(http.MethodGet, "http://panel.example/api/users", nil)
	blocked.Header.Set("X-Requested-With", "XMLHttpRequest")
	blocked.AddCookie(oldCookie)
	blockedRecorder := httptest.NewRecorder()
	router.ServeHTTP(blockedRecorder, blocked)
	var blockedResult Msg
	if err := json.Unmarshal(blockedRecorder.Body.Bytes(), &blockedResult); err != nil || blockedRecorder.Code != http.StatusForbidden || blockedResult.Success {
		t.Fatalf("default credential session reached admin APIs: status=%d body=%s err=%v", blockedRecorder.Code, blockedRecorder.Body.String(), err)
	}

	change := func(id string) Msg {
		t.Helper()
		form := url.Values{"id": {strconv.FormatUint(uint64(user.Id), 10)}, "oldPass": {"admin"}, "newUsername": {"secure-admin"}, "newPass": {"a-secure-password-with-15-chars"}}
		if id != "" {
			form.Set("id", id)
		}
		request := httptest.NewRequest(http.MethodPost, "http://panel.example/api/changePass", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", "http://panel.example")
		request.AddCookie(oldCookie)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var result Msg
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode credential change response: %s (%v)", recorder.Body.String(), err)
		}
		return result
	}
	wrongID := change(strconv.FormatUint(uint64(user.Id+1), 10))
	if wrongID.Success {
		t.Fatal("limited session changed a different account")
	}
	changed := change("")
	if !changed.Success {
		t.Fatalf("default credentials could not be changed: %#v", changed)
	}

	oldStatusRequest := httptest.NewRequest(http.MethodGet, "http://panel.example/api/checkLogin", nil)
	oldStatusRequest.Header.Set("X-Requested-With", "XMLHttpRequest")
	oldStatusRequest.AddCookie(oldCookie)
	oldStatusRecorder := httptest.NewRecorder()
	router.ServeHTTP(oldStatusRecorder, oldStatusRequest)
	var oldStatus Msg
	if err := json.Unmarshal(oldStatusRecorder.Body.Bytes(), &oldStatus); err != nil || oldStatus.Success || oldStatus.Msg != "Invalid login" {
		t.Fatalf("credential rotation did not revoke the limited session: %s err=%v", oldStatusRecorder.Body.String(), err)
	}

	newCookie, newLogin := login("secure-admin", "a-secure-password-with-15-chars")
	if newLogin.Obj != nil {
		t.Fatalf("ordinary login response changed unexpectedly: %#v", newLogin.Obj)
	}
	fullAccess := httptest.NewRequest(http.MethodGet, "http://panel.example/api/users", nil)
	fullAccess.Header.Set("X-Requested-With", "XMLHttpRequest")
	fullAccess.AddCookie(newCookie)
	fullAccessRecorder := httptest.NewRecorder()
	router.ServeHTTP(fullAccessRecorder, fullAccess)
	var fullAccessResult Msg
	if err := json.Unmarshal(fullAccessRecorder.Body.Bytes(), &fullAccessResult); err != nil || !fullAccessResult.Success {
		t.Fatalf("rotated administrator could not access panel APIs: %s err=%v", fullAccessRecorder.Body.String(), err)
	}
}
