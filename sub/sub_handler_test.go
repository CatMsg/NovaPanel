package sub

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/gin-gonic/gin"
)

func TestRequestedSubscriptionFormatNegotiatesClashClients(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, userAgent := range []string{
		"clash.meta",
		"mihomo/1.19.28",
		"OpenClash",
		"Shadowrocket/3000",
		"Stash/2.6",
	} {
		context, _ := gin.CreateTestContext(httptest.NewRecorder())
		context.Request = httptest.NewRequest("GET", "/sub/alice", nil)
		context.Request.Header.Set("User-Agent", userAgent)

		format, selected, negotiated := requestedSubscriptionFormat(context)
		if format != "clash" || !selected || !negotiated {
			t.Fatalf("unexpected result for %q: %q %v %v", userAgent, format, selected, negotiated)
		}
	}
}

func TestRequestedSubscriptionFormatPreservesExplicitFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest("GET", "/sub/alice?format=json", nil)
	context.Request.Header.Set("User-Agent", "clash.meta")

	format, selected, negotiated := requestedSubscriptionFormat(context)
	if format != "json" || !selected || negotiated {
		t.Fatalf("explicit format must win: %q %v %v", format, selected, negotiated)
	}
}

func TestRequestedSubscriptionFormatKeepsLegacyPlainOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest("GET", "/sub/alice", nil)
	context.Request.Header.Set("User-Agent", "curl/8.7.1")

	format, selected, negotiated := requestedSubscriptionFormat(context)
	if format != "" || selected || negotiated {
		t.Fatalf("legacy client must keep plain subscription: %q %v %v", format, selected, negotiated)
	}
}

func TestRequestedUserSubscriptionFormatNegotiatesBrowserAccept(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name       string
		accept     string
		userAgent  string
		wantFormat string
		selected   bool
	}{
		{name: "browser", accept: "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", userAgent: "Mozilla/5.0", wantFormat: "info", selected: true},
		{name: "html refused", accept: "text/html;q=0,*/*;q=1", userAgent: "curl/8.7.1"},
		{name: "cli wildcard", accept: "*/*", userAgent: "curl/8.7.1"},
		{name: "clash wins over browser accept", accept: "text/html", userAgent: "Mihomo/1.19", wantFormat: "clash", selected: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Request = httptest.NewRequest(http.MethodGet, "/sub/alice", nil)
			context.Request.Header.Set("Accept", test.accept)
			context.Request.Header.Set("User-Agent", test.userAgent)

			format, selected, negotiated := requestedUserSubscriptionFormat(context)
			if format != test.wantFormat || selected != test.selected || !negotiated {
				t.Fatalf("unexpected result: %q %v %v", format, selected, negotiated)
			}
		})
	}
}

func TestRequestedUserSubscriptionFormatExplicitRawAndInfo(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, test := range []struct {
		query string
		want  string
	}{
		{query: "raw", want: "raw"},
		{query: "info", want: "info"},
		{query: "html", want: "html"},
	} {
		context, _ := gin.CreateTestContext(httptest.NewRecorder())
		context.Request = httptest.NewRequest(http.MethodGet, "/sub/alice?format="+test.query, nil)
		context.Request.Header.Set("Accept", "text/html")
		context.Request.Header.Set("User-Agent", "Mihomo/1.19")

		format, selected, negotiated := requestedUserSubscriptionFormat(context)
		if format != test.want || !selected || negotiated {
			t.Fatalf("explicit %q must win: %q %v %v", test.query, format, selected, negotiated)
		}
	}
}

func TestSubscriptionHandlerBrowserAndLegacyFormats(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := database.InitDB(filepath.Join(t.TempDir(), "subscription-handler.db")); err != nil {
		t.Fatalf("init database: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte("vless://upstream@proxy.example:443#node\n"))
	}))
	t.Cleanup(upstream.Close)
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subEncode", Value: "false"},
		model.Setting{Key: "subShowInfo", Value: "false"},
		model.Setting{Key: "subMode", Value: "master"},
		model.Setting{Key: "subMasterSources", Value: testInternalSourceURL(upstream.URL) + "/sub"},
	)
	client := model.Client{
		Enable:   true,
		Name:     "alice",
		Config:   []byte(`{}`),
		Inbounds: []byte(`[]`),
		Links:    []byte(`[{"type":"local","uri":"test://legacy"}]`),
		Volume:   10 << 30,
		Up:       1 << 30,
		Down:     2 << 30,
	}
	if err := database.GetDB().Create(&client).Error; err != nil {
		t.Fatalf("create client: %v", err)
	}
	disabled := model.Client{Enable: false, Name: "disabled", Config: []byte(`{}`), Inbounds: []byte(`[]`), Links: []byte(`[]`)}
	if err := database.GetDB().Create(&disabled).Error; err != nil {
		t.Fatalf("create disabled client: %v", err)
	}

	router := gin.New()
	NewSubHandler(router.Group("/sub"))

	request := func(target, accept, userAgent string) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Accept", accept)
		req.Header.Set("User-Agent", userAgent)
		router.ServeHTTP(recorder, req)
		return recorder
	}

	browser := request("/sub/alice", "text/html,application/xhtml+xml", "Mozilla/5.0")
	if browser.Code != http.StatusOK || !strings.HasPrefix(browser.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("browser response: status=%d content-type=%q body=%q", browser.Code, browser.Header().Get("Content-Type"), browser.Body.String())
	}
	if !strings.Contains(browser.Body.String(), `data-testid="client-name">alice`) {
		t.Fatalf("browser response did not render user center")
	}
	if browser.Header().Get("Cache-Control") != "private, no-store" || browser.Header().Get("Content-Security-Policy") == "" || browser.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("user center security headers are incomplete: %v", browser.Header())
	}
	firstNonce := assertUserCenterScriptNonce(t, browser)
	if got := browser.Header().Get("Vary"); !strings.Contains(got, "Accept") || !strings.Contains(got, "User-Agent") {
		t.Fatalf("browser negotiation must vary on Accept and User-Agent: %q", got)
	}
	assertSensitiveSubscriptionHeaders(t, browser)

	raw := request("/sub/alice?format=raw", "text/html", "Mozilla/5.0")
	if raw.Code != http.StatusOK || raw.Body.String() != "test://legacy" {
		t.Fatalf("explicit raw response regressed: status=%d body=%q", raw.Code, raw.Body.String())
	}
	assertSensitiveSubscriptionHeaders(t, raw)

	legacy := request("/sub/alice", "*/*", "curl/8.7.1")
	if legacy.Code != http.StatusOK || legacy.Body.String() != raw.Body.String() {
		t.Fatalf("legacy response differs from explicit raw: legacy=%q raw=%q", legacy.Body.String(), raw.Body.String())
	}
	if got := legacy.Header().Get("Vary"); !strings.Contains(got, "Accept") || !strings.Contains(got, "User-Agent") {
		t.Fatalf("legacy negotiated response must vary on Accept and User-Agent: %q", got)
	}
	assertSensitiveSubscriptionHeaders(t, legacy)

	disabledInfo := request("/sub/disabled?format=info", "*/*", "curl/8.7.1")
	if disabledInfo.Code != http.StatusOK || !strings.Contains(disabledInfo.Body.String(), `data-testid="enabled-state"><span class="dot"></span>已停用`) {
		t.Fatalf("disabled client info did not render: status=%d body=%q", disabledInfo.Code, disabledInfo.Body.String())
	}
	if secondNonce := assertUserCenterScriptNonce(t, disabledInfo); secondNonce == firstNonce {
		t.Fatal("user-center script nonce was reused across responses")
	}
	assertSensitiveSubscriptionHeaders(t, disabledInfo)

	jsonResponse := request("/sub/alice?format=json", "*/*", "sing-box/1.13")
	if jsonResponse.Code != http.StatusOK || !strings.Contains(jsonResponse.Body.String(), `"outbounds"`) {
		t.Fatalf("json response regressed: status=%d body=%q", jsonResponse.Code, jsonResponse.Body.String())
	}
	assertSensitiveSubscriptionHeaders(t, jsonResponse)

	clash := request("/sub/alice?format=clash", "*/*", "curl/8.7.1")
	if clash.Code != http.StatusOK || !strings.Contains(clash.Body.String(), "proxies:") {
		t.Fatalf("clash response regressed: status=%d body=%q", clash.Code, clash.Body.String())
	}
	assertSensitiveSubscriptionHeaders(t, clash)

	aggregate := request("/sub/aggregate", "*/*", "curl/8.7.1")
	if aggregate.Code != http.StatusOK || !strings.Contains(aggregate.Body.String(), "vless://upstream@proxy.example:443#node") {
		t.Fatalf("aggregate response regressed: status=%d body=%q", aggregate.Code, aggregate.Body.String())
	}
	assertSensitiveSubscriptionHeaders(t, aggregate)

	head := httptest.NewRecorder()
	headRequest := httptest.NewRequest(http.MethodHead, "/sub/alice", nil)
	router.ServeHTTP(head, headRequest)
	if head.Code != http.StatusOK || head.Header().Get("Subscription-Userinfo") != "upload=1073741824; download=2147483648; total=10737418240; expire=0" {
		t.Fatalf("HEAD response regressed: status=%d headers=%v", head.Code, head.Header())
	}
	assertSensitiveSubscriptionHeaders(t, head)

	aggregateHead := httptest.NewRecorder()
	aggregateHeadRequest := httptest.NewRequest(http.MethodHead, "/sub/aggregate", nil)
	router.ServeHTTP(aggregateHead, aggregateHeadRequest)
	if aggregateHead.Code != http.StatusOK {
		t.Fatalf("aggregate HEAD response regressed: status=%d headers=%v", aggregateHead.Code, aggregateHead.Header())
	}
	assertSensitiveSubscriptionHeaders(t, aggregateHead)

	aggregateJSONHead := httptest.NewRecorder()
	aggregateJSONHeadRequest := httptest.NewRequest(http.MethodHead, "/sub/aggregate?format=json", nil)
	router.ServeHTTP(aggregateJSONHead, aggregateJSONHeadRequest)
	if aggregateJSONHead.Code != http.StatusOK {
		t.Fatalf("aggregate JSON HEAD response regressed: status=%d headers=%v", aggregateJSONHead.Code, aggregateJSONHead.Header())
	}
	assertSensitiveSubscriptionHeaders(t, aggregateJSONHead)
	// A shared URL is keyed by product, never by untrusted forwarded addresses.
	for _, agent := range []string{"Mihomo/1.19.34", "Mihomo/1.19.35"} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/sub/aggregate?format=raw", nil)
		req.RemoteAddr = "[2001:db8::5]:5443"
		req.Header.Set("User-Agent", agent)
		req.Header.Set("X-Forwarded-For", "198.51.100.3")
		req.Header.Set("CF-Connecting-IP", "198.51.100.4")
		router.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatal(recorder.Code)
		}
	}
	rows, err := SubscriptionAccess(client.Id)
	if err != nil || len(rows) != 3 {
		t.Fatalf("ordinary: %+v %v", rows, err)
	}
	for _, row := range rows {
		if row.FirstAt == 0 || row.LastAt < row.FirstAt || row.IP != "192.0.2.1" {
			t.Fatal(row)
		}
		switch row.App {
		case "curl":
			if row.Version != "8.7.1" || row.Pulls != 2 || row.Format != "clash" {
				t.Fatal(row)
			}
		case "sing-box":
			if row.Version != "1.13" || row.Format != "json" || row.Pulls != 1 {
				t.Fatal(row)
			}
		case "unknown":
			if row.Version != "" || row.Pulls != 1 {
				t.Fatal(row)
			}
		default:
			t.Fatal(row)
		}
	}
	if rows, err := SubscriptionAccess(disabled.Id); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	tag := AggregateTag(client.Id)
	if tag == "" || AggregateTag(disabled.Id) != "" {
		t.Fatal("incorrect aggregate eligibility")
	}
	tagged := "/sub/aggregate/" + tag
	if request(tagged+"?format=raw", "", "Shadowrocket/3").Code != 200 {
		t.Fatal("tagged pull")
	}
	for _, method := range []string{"GET", "HEAD"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, tagged+"x", nil))
		if w.Code != 404 {
			t.Fatal("accepted modified tag", method, w.Code)
		}
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("HEAD", tagged, nil))
	if w.Code != 200 {
		t.Fatal("tagged HEAD", w.Code)
	}
	if rows, err := SubscriptionAccess(client.Id); err != nil || len(rows) != 4 {
		t.Fatal(rows, err)
	}
	if err := database.GetDB().Delete(&client).Error; err != nil {
		t.Fatal(err)
	}
	if rows, err := SubscriptionAccess(client.Id); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if request(tagged, "", "").Code != 404 {
		t.Fatal("accepted deleted account")
	}
	aggregateRows, err := SubscriptionAccess(0)
	if err != nil || len(aggregateRows) != 2 {
		t.Fatal(aggregateRows, err)
	}
	for _, row := range aggregateRows {
		switch row.App {
		case "curl":
			if row.Pulls != 1 {
				t.Fatal(row)
			}
		case "Mihomo":
			if row.Pulls != 2 || row.Version != "1.19.35" || row.IP != "2001:db8::5" || row.Format != "raw" {
				t.Fatal(row)
			}
		default:
			t.Fatal(row)
		}
	}

}

func TestSubscriptionHandlerBoundsCacheAcrossUntrustedClashHosts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := database.InitDB(filepath.Join(t.TempDir(), "subscription-host-cache.db")); err != nil {
		t.Fatalf("init database: %v", err)
	}
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subShowInfo", Value: "false"},
		model.Setting{Key: "subClashExt", Value: ""},
		model.Setting{Key: "subUpdates", Value: "24"},
	)
	client := model.Client{
		Enable:   true,
		Name:     "cache-user",
		Config:   []byte(`{}`),
		Inbounds: []byte(`[]`),
		Links:    []byte(`[]`),
	}
	if err := database.GetDB().Create(&client).Error; err != nil {
		t.Fatalf("create test client: %v", err)
	}

	previousCache := subResultCache
	subResultCache = newSubscriptionResultCache()
	t.Cleanup(func() { subResultCache = previousCache })
	router := gin.New()
	NewSubHandler(router.Group("/sub"))
	for i := 0; i < subCacheMaxEntries+16; i++ {
		request := httptest.NewRequest(http.MethodGet, "/sub/cache-user?format=clash", nil)
		request.Host = fmt.Sprintf("attacker-%d.example", i)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("request with host %q returned %d: %s", request.Host, response.Code, response.Body.String())
		}
	}
	if len(subResultCache.entries) > subCacheMaxEntries || subResultCache.bytes > subCacheMaxBytes {
		t.Fatalf("untrusted Host values exceeded cache bounds: entries=%d bytes=%d", len(subResultCache.entries), subResultCache.bytes)
	}
}

func assertUserCenterScriptNonce(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	const prefix = "script-src 'nonce-"
	policy := response.Header().Get("Content-Security-Policy")
	start := strings.Index(policy, prefix)
	if start < 0 {
		t.Fatalf("CSP does not allow a per-response script nonce: %q", policy)
	}
	start += len(prefix)
	end := strings.IndexByte(policy[start:], '\'')
	if end < 0 {
		t.Fatalf("CSP nonce directive is malformed: %q", policy)
	}
	nonce := policy[start : start+end]
	if nonce == "" || strings.Contains(policy, "script-src 'unsafe-inline'") {
		t.Fatalf("CSP nonce is empty or inline scripts remain unrestricted: %q", policy)
	}
	if !strings.Contains(response.Body.String(), `<script nonce="`+nonce+`">`) {
		t.Fatal("HTML inline script nonce does not match the CSP header")
	}
	return nonce
}

func TestSubscriptionHandlerReportsUnavailableUpstreamAsBadGateway(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := database.InitDB(filepath.Join(t.TempDir(), "subscription-upstream-error.db")); err != nil {
		t.Fatalf("init database: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		http.Error(writer, "temporarily unavailable", http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subMode", Value: "master"},
		model.Setting{Key: "subMasterSources", Value: testInternalSourceURL(upstream.URL)},
	)

	router := gin.New()
	NewSubHandler(router.Group("/sub"))
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/sub/aggregate", nil)
	router.ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("aggregate status = %d, want 502; body=%q", response.Code, response.Body.String())
	}
	if response.Header().Get("Retry-After") != "5" {
		t.Fatalf("Retry-After = %q, want 5", response.Header().Get("Retry-After"))
	}
}

func TestAggregateRequestLimitReturnsRetryableUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for range cap(aggregateRequestSlots) {
		aggregateRequestSlots <- struct{}{}
	}
	defer func() {
		for range cap(aggregateRequestSlots) {
			<-aggregateRequestSlots
		}
	}()

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/sub/aggregate", nil)
	(&SubHandler{}).aggregate(context)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("overloaded aggregate status = %d, want 503", recorder.Code)
	}
	if recorder.Header().Get("Retry-After") != "3" {
		t.Fatalf("overloaded aggregate Retry-After = %q, want 3", recorder.Header().Get("Retry-After"))
	}
}

func TestBeginAggregateRequestReleaseCancelsContextAndFreesSlot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ginContext, _ := gin.CreateTestContext(recorder)
	ginContext.Request = httptest.NewRequest(http.MethodGet, "/sub/aggregate", nil)

	ctx, release, ok := beginAggregateRequest(ginContext)
	if !ok {
		t.Fatal("aggregate request slot was unexpectedly unavailable")
	}
	release()
	if ctx.Err() != context.Canceled {
		t.Fatalf("released aggregate context error = %v, want canceled", ctx.Err())
	}
	if len(aggregateRequestSlots) != 0 {
		t.Fatalf("aggregate request slot was not released: %d slots remain occupied", len(aggregateRequestSlots))
	}
}

func TestUserSubscriptionRequestLimitReturnsRetryableUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for range cap(userSubscriptionRequestSlots) {
		userSubscriptionRequestSlots <- struct{}{}
	}
	defer func() {
		for range cap(userSubscriptionRequestSlots) {
			<-userSubscriptionRequestSlots
		}
	}()

	handler := &SubHandler{}
	for _, test := range []struct {
		name    string
		method  string
		handler func(*gin.Context)
	}{
		{name: "GET", method: http.MethodGet, handler: handler.subs},
		{name: "HEAD", method: http.MethodHead, handler: handler.subHeaders},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ginContext, _ := gin.CreateTestContext(recorder)
			ginContext.Request = httptest.NewRequest(test.method, "/sub/alice?format=raw", nil)
			ginContext.Params = gin.Params{{Key: "subid", Value: "alice"}}
			test.handler(ginContext)

			if recorder.Code != http.StatusServiceUnavailable {
				t.Fatalf("overloaded user subscription status = %d, want 503", recorder.Code)
			}
			if recorder.Header().Get("Retry-After") != "3" {
				t.Fatalf("overloaded user subscription Retry-After = %q, want 3", recorder.Header().Get("Retry-After"))
			}
		})
	}
}

func TestUserCenterRequestUsesUserSubscriptionLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for range cap(userSubscriptionRequestSlots) {
		userSubscriptionRequestSlots <- struct{}{}
	}
	defer func() {
		for range cap(userSubscriptionRequestSlots) {
			<-userSubscriptionRequestSlots
		}
	}()

	router := gin.New()
	NewSubHandler(router.Group("/sub"))
	for _, request := range []struct {
		name   string
		target string
		accept string
	}{
		{name: "explicit info format", target: "/sub/alice?format=info", accept: "*/*"},
		{name: "browser negotiated format", target: "/sub/alice", accept: "text/html"},
	} {
		t.Run(request.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, request.target, nil)
			req.Header.Set("Accept", request.accept)
			router.ServeHTTP(recorder, req)

			if recorder.Code != http.StatusServiceUnavailable {
				t.Fatalf("overloaded user-center status = %d, want 503", recorder.Code)
			}
			if recorder.Header().Get("Retry-After") != "3" {
				t.Fatalf("overloaded user-center Retry-After = %q, want 3", recorder.Header().Get("Retry-After"))
			}
		})
	}
}

func TestBeginUserSubscriptionRequestReleaseCancelsContextAndFreesSlot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ginContext, _ := gin.CreateTestContext(recorder)
	ginContext.Request = httptest.NewRequest(http.MethodGet, "/sub/alice", nil)

	ctx, release, ok := beginUserSubscriptionRequest(ginContext)
	if !ok {
		t.Fatal("user subscription request slot was unexpectedly unavailable")
	}
	release()
	if ctx.Err() != context.Canceled {
		t.Fatalf("released subscription context error = %v, want canceled", ctx.Err())
	}
	if len(userSubscriptionRequestSlots) != 0 {
		t.Fatalf("user subscription request slot was not released: %d slots remain occupied", len(userSubscriptionRequestSlots))
	}
}

func assertSensitiveSubscriptionHeaders(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Header().Get("Cache-Control") != "private, no-store" {
		t.Errorf("subscription response must not be cached: Cache-Control=%q", response.Header().Get("Cache-Control"))
	}
	if response.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("subscription response must disable MIME sniffing: X-Content-Type-Options=%q", response.Header().Get("X-Content-Type-Options"))
	}
	if response.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("subscription response must not expose its URL as a referrer: Referrer-Policy=%q", response.Header().Get("Referrer-Policy"))
	}
}

func TestAccessProduct(t *testing.T) {
	for _, tc := range [][3]string{
		{"mihomo/1.19.35", "Mihomo", "1.19.35"},
		{"Shadowrocket/2.2.61 (iPhone; iOS 18)", "Shadowrocket", "2.2.61"},
		{"Clash.Meta/v1.19.1", "Clash.Meta", "1.19.1"},
		{"Mihomo/private-token", "Mihomo", ""},
		{"Mozilla/5.0 secret", "unknown", ""},
	} {
		if app, v := accessProduct(tc[0]); app != tc[1] || v != tc[2] {
			t.Errorf("got %q %q", app, v)
		}
	}
}

func TestAggregateOwnerIsolation(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "owner.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	seedSubscriptionTestSettings(t, model.Setting{Key: "subMode", Value: "master"})
	db := database.GetDB()
	for _, name := range []string{"first", "second"} {
		if err := db.Create(&model.Client{Name: name, Enable: true, Config: []byte("{}"), Inbounds: []byte("[]"), Links: []byte("[]")}).Error; err != nil {
			t.Fatal(err)
		}
	}
	one, two := AggregateTag(1), AggregateTag(2)
	if one == "" || two == "" || one == two {
		t.Fatal("expected distinct tags")
	}
	router := gin.New()
	router.GET("/:tag", taggedAggregate(func(c *gin.Context) { c.String(200, "test"); recordPull(c, "", "raw", true) }))
	check := func(tag string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/"+tag, nil))
		if w.Code != want {
			t.Fatalf("got %d, expected %d", w.Code, want)
		}
	}
	check("2"+one[1:], 404)
	check(one, 200)
	check(two, 200)
	check(two, 200)
	for id, want := range []int64{0, 1, 2} {
		var n int64
		if err := db.Table("subscription_events").Where("client_id=?", id).Count(&n).Error; err != nil || n != want {
			t.Fatal(id, n, err)
		}
	}
	for _, q := range []string{"name='changed'", "name='first',expiry=1", "expiry=0,volume=1,up=1", "volume=0,enable=0"} {
		if err := db.Exec("UPDATE clients SET " + q + " WHERE id=1").Error; err != nil {
			t.Fatal(err)
		}
		check(one, 404)
	}
	seedSubscriptionTestSettings(t, model.Setting{Key: "subMode", Value: "slave"})
	check(two, 404)
}
