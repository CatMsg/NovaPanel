package api

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
)

func TestLoginSessionCookieAttributes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name           string
		requestURL     string
		origin         string
		remoteAddr     string
		forwardedProto string
		trustedProxies string
		directTLS      bool
		wantSecure     bool
	}{
		{
			name:       "direct TLS",
			requestURL: "https://panel.example:9999/api/login",
			origin:     "https://panel.example:9999",
			directTLS:  true,
			wantSecure: true,
		},
		{
			name:           "trusted TLS-terminating proxy",
			requestURL:     "http://panel.example:9999/api/login",
			origin:         "https://panel.example:9999",
			remoteAddr:     "203.0.113.12:8080",
			forwardedProto: "https",
			trustedProxies: "203.0.113.0/24",
			wantSecure:     true,
		},
		{
			name:           "untrusted forwarded scheme",
			requestURL:     "http://panel.example:9999/api/login",
			origin:         "http://panel.example:9999",
			remoteAddr:     "198.51.100.12:8080",
			forwardedProto: "https",
			wantSecure:     false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			router := gin.New()
			router.Use(sessions.Sessions(SessionCookieName, cookie.NewStore([]byte("synthetic-session-cookie-test-key"))))
			router.Use(sameOriginAPIMiddleware(func() (string, error) { return test.trustedProxies, nil }))
			router.POST("/api/login", func(c *gin.Context) {
				if err := SetLoginUser(c, "admin", 60, initialSessionEpoch); err != nil {
					c.AbortWithStatus(http.StatusInternalServerError)
					return
				}
				c.Status(http.StatusNoContent)
			})

			request := httptest.NewRequest(http.MethodPost, test.requestURL, nil)
			request.Header.Set("Origin", test.origin)
			if test.remoteAddr != "" {
				request.RemoteAddr = test.remoteAddr
			}
			if test.forwardedProto != "" {
				request.Header.Set("X-Forwarded-Proto", test.forwardedProto)
			}
			if test.directTLS {
				request.TLS = &tls.ConnectionState{}
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusNoContent {
				t.Fatalf("login status = %d, want %d", recorder.Code, http.StatusNoContent)
			}

			cookies := recorder.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("Set-Cookie count = %d, want 1", len(cookies))
			}
			got := cookies[0]
			if got.Name != SessionCookieName || got.Path != "/" || !got.HttpOnly || got.Secure != test.wantSecure || got.SameSite != http.SameSiteLaxMode || got.MaxAge != 3600 {
				t.Fatalf("unexpected session cookie attributes: name=%q path=%q httpOnly=%v secure=%v sameSite=%v maxAge=%d", got.Name, got.Path, got.HttpOnly, got.Secure, got.SameSite, got.MaxAge)
			}
		})
	}
}
