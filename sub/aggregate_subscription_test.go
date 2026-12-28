package sub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/service"
	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
)

func TestSubscriptionSourceWithFormatPreservesExistingQuery(t *testing.T) {
	got, err := subscriptionSourceWithFormat("https://example.com/sub/alice?token=secret&format=json", "clash")
	if err != nil {
		t.Fatalf("add format: %v", err)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse result: %v", err)
	}
	if parsed.Query().Get("token") != "secret" || parsed.Query().Get("format") != "clash" {
		t.Fatalf("unexpected source query: %s", got)
	}
}

func TestAggregateSourcePreservesQueryEncoding(t *testing.T) {
	const base = "https://example.invalid/profile?"
	const signed = "z=x%20y&token=%2f%2B&flag&token=last"
	for _, tc := range []struct{ query, format, want string }{
		{signed, "", signed},
		{signed + "&format=raw", "", signed + "&format=raw"},
		{signed + "&format=vendor", "", signed + "&format=vendor"},
		{"format=json&" + signed + "&%66ormat=%20Clash%20", "", signed},
		{"format=clash&" + signed, "json", signed + "&format=json"},
		{signed + "&format=json", "clash", signed + "&format=clash"},
	} {
		got, err := subscriptionSourceWithFormat(base+tc.query+"#section", tc.format)
		if err != nil || got != base+tc.want+"#section" {
			t.Errorf("format %q query %q: got %q, %v, want query %q", tc.format, tc.query, got, err, tc.want)
		}
	}
}

func TestAggregatePlainLinkShape(t *testing.T) {
	want := []string{"vmess://eyJwcyI6ImVkZ2UifQ==", "ss://YWVzLTI1Ni1nY206dGVzdA==@edge.example:443#ss", "custom-protocol://[2001:db8::1]:443"}
	data := "server: bad.example\nport: 443\nscheme:/path\nscheme://#fragment\n" + strings.Join(want, "\n")
	if got := aggregateValidPlainLinks(data); !jsonValueEquals(got, want) {
		t.Fatalf("raw links = %q, want %q", got, want)
	}
}

func TestAggregateRejectsUnusableSourcesBeforeCountingUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := database.InitDB(filepath.Join(t.TempDir(), "aggregate-usability.db")); err != nil {
		t.Fatal(err)
	}
	const badYAML = "proxies:\n  - name: edge\n    type: direct\n    server: bad.example\n    port: 443\n  - name: missing-type\n  - name: selection\n    type: selector\n  - name: test\n    type: url-test\n"
	const cycle = `{"type":"socks","tag":"bad-a","server":"bad.example","server_port":1080,"detour":"bad-b"},
		{"type":"socks","tag":"bad-b","server":"bad.example","server_port":1080,"detour":"bad-a"},
		{"type":"socks","tag":"bad-child","server":"bad.example","server_port":1080,"detour":"bad-a"},
		{"type":"socks","tag":"bad-self","server":"bad.example","server_port":1080,"detour":"bad-self"}`
	var goodRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		good := r.URL.Path == "/good"
		if good {
			goodRequests.Add(1)
			w.Header().Set("Subscription-Userinfo", "upload=7")
		} else {
			w.Header().Set("Subscription-Userinfo", "upload=99")
		}
		switch r.URL.Query().Get("format") {
		case "json":
			nodes := cycle
			if good {
				nodes += `,{"type":"socks","tag":"edge","server":"good.example","server_port":1080}`
			}
			_, _ = fmt.Fprintf(w, `{"outbounds":[%s]}`, nodes)
		case "clash":
			body := badYAML
			if good {
				body += "  - name: edge\n    type: socks5\n    server: good.example\n    port: 1080\n"
			}
			_, _ = w.Write([]byte(body))
		default:
			body := badYAML
			if good {
				body += "custom-protocol://good.example\n"
			}
			_, _ = w.Write([]byte(body))
		}
	}))
	defer server.Close()
	base := testInternalSourceURL(server.URL)
	router := gin.New()
	NewSubHandler(router.Group("/sub"))
	for _, partial := range []bool{false, true} {
		sources := base + "/bad"
		if partial {
			sources += "\n" + base + "/good?format=clash\n" + base + "/good?format=raw"
		}
		seedSubscriptionTestSettings(t, model.Setting{Key: "subMode", Value: "master"},
			model.Setting{Key: "subEncode", Value: "false"}, model.Setting{Key: "subMasterSources", Value: sources})
		for _, format := range []string{"raw", "clash", "json"} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				t.Run(fmt.Sprintf("%s/%s/partial=%t", format, method, partial), func(t *testing.T) {
					before := goodRequests.Load()
					response := httptest.NewRecorder()
					router.ServeHTTP(response, httptest.NewRequest(method, "/sub/aggregate?format="+format, nil))
					status := GetAggregateSourceStatus()
					if status == nil || len(status.Skipped) != 1 || status.Skipped[0].Index != 1 {
						t.Fatalf("unexpected skipped sources: %+v", status)
					}
					if !partial {
						if response.Code != http.StatusBadGateway {
							t.Fatalf("all unusable: status = %d, want 502", response.Code)
						}
						return
					}
					if response.Code != http.StatusOK || goodRequests.Load()-before != 1 || !strings.HasPrefix(response.Header().Get("Subscription-Userinfo"), "upload=7;") {
						t.Fatalf("partial status=%d, good requests=%d, headers=%v", response.Code, goodRequests.Load()-before, response.Header())
					}
					if method == http.MethodGet {
						body := response.Body.String()
						if !strings.Contains(body, "good.example") || strings.Contains(body, "bad.example") || strings.Contains(body, "2.edge") {
							t.Fatalf("unexpected nodes or name collision: %s", body)
						}
						if format == "raw" && body != "custom-protocol://good.example" {
							t.Fatalf("unexpected raw links: %q", body)
						}
					}
				})
			}
		}
	}
}

func TestAggregateLongDetourChain(t *testing.T) {
	const count = 4096
	nodes := make([]map[string]interface{}, count)
	for i := range nodes {
		nodes[i] = map[string]interface{}{"tag": fmt.Sprint(i), "type": "socks"}
		if i+1 < count {
			nodes[i]["detour"] = fmt.Sprint(i + 1)
		}
	}
	var outbounds []map[string]interface{}
	var tags []string
	if err := appendAggregateOutbounds(nodes, 0, nil, &outbounds, &tags, map[string]string{}, map[string]struct{}{}); err != nil {
		t.Fatal(err)
	}
	if len(tags) != count || tags[0] != "0" || tags[count-1] != fmt.Sprint(count-1) {
		t.Fatalf("chain truncated or reordered, got %d tags", len(tags))
	}
}

func TestAggregateBudgetsTimeoutsAndHonorsCancellation(t *testing.T) {
	started := make(chan struct{}, 8)
	var goodRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			started <- struct{}{}
			<-r.Context().Done()
			return
		}
		goodRequests.Add(1)
		switch r.URL.Query().Get("format") {
		case "clash":
			_, _ = w.Write([]byte("proxies:\n  - name: edge\n    type: socks5\n    server: edge.example\n    port: 1080\n"))
		case "json":
			_, _ = w.Write([]byte(`{"outbounds":[{"type":"socks","tag":"edge","server":"edge.example","server_port":1080}]}`))
		default:
			_, _ = w.Write([]byte("custom://edge.example\n"))
		}
	}))
	defer server.Close()
	if err := database.InitDB(filepath.Join(t.TempDir(), "aggregate-timeouts.db")); err != nil {
		t.Fatal(err)
	}
	base := testInternalSourceURL(server.URL)
	seedSubscriptionTestSettings(t, model.Setting{Key: "subMode", Value: "master"}, model.Setting{Key: "subEncode", Value: "false"},
		model.Setting{Key: "subMasterSources", Value: base + "/slow\n" + base + "/good"})
	for _, format := range []string{"", "clash", "json"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		result, _, err := (&AggregateService{}).GetAggregateContext(ctx, format, "panel.example")
		cancel()
		if err != nil || result == nil || !strings.Contains(*result, "edge.example") {
			t.Fatalf("format %q: later healthy source lost: %v", format, err)
		}
		status := GetAggregateSourceStatus()
		if status == nil || len(status.Skipped) != 1 || status.Skipped[0] != (AggregateSourceFailure{Index: 1, Reason: "unavailable"}) {
			t.Fatalf("format %q timeout status: %+v", format, status)
		}
		<-started
	}

	before := goodRequests.Load()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, _, err := (&AggregateService{}).GetAggregateContext(ctx, "", "panel.example"); done <- err }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow source was not requested")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled aggregate did not return")
	}
	if goodRequests.Load() != before {
		t.Fatal("request continued to later source after cancellation")
	}
}

func TestAggregateSkipsInvalidSourcesButAcceptsDuplicateNodes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bad := r.URL.Path == "/bad"
		switch r.URL.Query().Get("format") {
		case "clash":
			if bad {
				_, _ = w.Write([]byte("proxies:\n  - type: socks5\n    server: bad.example\n    port: 1080\n"))
				return
			}
			_, _ = w.Write([]byte("proxies:\n  - name: edge\n    type: socks5\n    server: edge.example\n    port: 1080\n"))
		case "json":
			if bad {
				_, _ = w.Write([]byte(`{"outbounds":[{"type":"selector","tag":"proxy","outbounds":["direct"]}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"outbounds":[{"type":"socks","tag":"edge","server":"edge.example","server_port":1080}]}`))
		default:
			if bad {
				_, _ = w.Write([]byte("<html>service unavailable</html>"))
				return
			}
			_, _ = w.Write([]byte("custom-protocol://edge.example\n"))
		}
	}))
	defer server.Close()
	if err := database.InitDB(filepath.Join(t.TempDir(), "invalid-aggregate.db")); err != nil {
		t.Fatal(err)
	}
	base := testInternalSourceURL(server.URL)
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subMode", Value: "master"}, model.Setting{Key: "subEncode", Value: "false"},
		model.Setting{Key: "subMasterSources", Value: base + "/good\n" + base + "/duplicate\n" + base + "/bad?token=aggregate-synthetic-sensitive-token"},
	)
	router := gin.New()
	NewSubHandler(router.Group("/sub"))
	for _, format := range []string{"", "clash", "json"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sub/aggregate?format="+format, nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "edge.example") || strings.Contains(response.Body.String(), "service unavailable") {
			t.Fatalf("format %q partial response: status=%d body=%s", format, response.Code, response.Body.String())
		}
		status := GetAggregateSourceStatus()
		if status == nil || len(status.Skipped) != 1 || status.Skipped[0] != (AggregateSourceFailure{Index: 3, Reason: "invalid"}) {
			t.Fatalf("format %q wrong invalid/duplicate status: %+v", format, status)
		}
		encoded, _ := json.Marshal(status)
		if strings.Contains(string(encoded), "secret") || strings.Contains(response.Body.String(), "secret") {
			t.Fatal("aggregate leaked upstream credential")
		}
	}
	seedSubscriptionTestSettings(t, model.Setting{Key: "subMasterSources", Value: base + "/bad?token=aggregate-synthetic-sensitive-token"})
	for _, format := range []string{"", "clash", "json"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sub/aggregate?format="+format, nil))
		if response.Code != http.StatusBadGateway || strings.Contains(response.Body.String(), "secret") {
			t.Fatalf("format %q all-invalid response: status=%d body=%s", format, response.Code, response.Body.String())
		}
	}
	for _, line := range logger.GetLogs(100, "warning") {
		if strings.Contains(line, "aggregate-synthetic-sensitive-token") || strings.Contains(line, base) {
			t.Fatalf("aggregate logs exposed an upstream URL: %s", line)
		}
	}
}

func TestClashProxiesFromSourcePreservesMasqueFields(t *testing.T) {
	proxies, err := clashProxiesFromSource(`proxies:
  - name: edge-masque
    type: masque
    server: edge.example.com
    port: 443
    network: quic
    private-key: client-private
    public-key: server-public
    uri: https://edge.example.com/.well-known/masque/ip/*/*/
    ip: 172.16.0.2/32
    sni: edge.example.com
    mtu: 1380
    udp: true
`)
	if err != nil {
		t.Fatalf("parse clash source: %v", err)
	}
	if len(proxies) != 1 {
		t.Fatalf("expected one proxy, got %d", len(proxies))
	}
	proxy := proxies[0]
	if proxy["type"] != "masque" || proxy["private-key"] != "client-private" || proxy["public-key"] != "server-public" {
		t.Fatalf("masque credentials were not preserved: %#v", proxy)
	}
	if proxy["ip"] != "172.16.0.2/32" || proxy["sni"] != "edge.example.com" || proxy["uri"] != "https://edge.example.com/.well-known/masque/ip/*/*/" {
		t.Fatalf("masque connection fields were not preserved: %#v", proxy)
	}
}

func TestConvertRawClashProxiesKeepsMasqueAndDeduplicatesNames(t *testing.T) {
	service := ClashService{}
	proxies := []map[string]interface{}{
		{
			"name": "edge-masque", "type": "masque", "server": "edge.example.com", "port": 443,
			"network": "quic", "private-key": "client-private", "public-key": "server-public",
			"uri": "https://edge.example.com/.well-known/masque/ip/*/*/",
			"ip":  "172.16.0.2/32", "sni": "edge.example.com", "mtu": 1380, "udp": true,
		},
		{"name": "edge-masque", "type": "ss", "server": "duplicate.example.com", "port": 8443},
	}

	result, err := service.ConvertRawClashProxies(proxies, basicClashConfig)
	if err != nil {
		t.Fatalf("render raw proxies: %v", err)
	}
	var config struct {
		Proxies []map[string]interface{} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal([]byte(result), &config); err != nil {
		t.Fatalf("parse rendered config: %v", err)
	}
	if len(config.Proxies) != 1 {
		t.Fatalf("expected duplicate names to be removed, got %#v", config.Proxies)
	}
	proxy := config.Proxies[0]
	if proxy["type"] != "masque" || proxy["private-key"] != "client-private" || proxy["mtu"] != 1380 || proxy["uri"] != "https://edge.example.com/.well-known/masque/ip/*/*/" {
		t.Fatalf("raw masque fields were changed: %#v", proxy)
	}
}

func TestClashAggregatePlainFallbackRejectsNonSubscriptionData(t *testing.T) {
	service := &AggregateService{}
	for _, data := range []string{"", "proxies: []", "<html>temporary error</html>", "not a proxy link"} {
		if proxies, err := service.clashProxiesFromPlainSource(data); err == nil || len(proxies) != 0 {
			t.Errorf("input %q returned proxies=%#v, err=%v; want an invalid-source error", data, proxies, err)
		}
	}
}

func TestConvertRawClashProxiesPreservesXHTTPOptions(t *testing.T) {
	service := ClashService{}
	input := []map[string]interface{}{{
		"name": "edge-xhttp", "type": "vless", "server": "edge.example.com", "port": 443,
		"uuid": "client-id", "network": "xhttp", "tls": true,
		"servername": "edge.example.com", "alpn": []interface{}{"h2"},
		"xhttp-opts": map[string]interface{}{
			"path":                "/upload",
			"host":                "front.example.com",
			"mode":                "packet-up",
			"no-grpc-header":      true,
			"x-padding-bytes":     "100-1000",
			"x-padding-obfs-mode": true,
			"headers":             map[string]interface{}{"x-edge": "preserve-me"},
			"reuse-settings": map[string]interface{}{
				"max-concurrency":     "16-32",
				"max-connections":     "0",
				"h-max-request-times": "600-900",
			},
			"download-settings": map[string]interface{}{
				"path": "/download",
				"host": "download.example.com",
			},
		},
	}}

	result, err := service.ConvertRawClashProxies(input, basicClashConfig)
	if err != nil {
		t.Fatalf("render raw XHTTP proxy: %v", err)
	}
	if outputPath := os.Getenv("NOVAPANEL_MIHOMO_XHTTP_CONFIG"); outputPath != "" {
		if err := os.WriteFile(outputPath, []byte(result), 0o600); err != nil {
			t.Fatalf("write generated XHTTP config for Mihomo acceptance: %v", err)
		}
	}
	var config struct {
		Proxies []map[string]interface{} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal([]byte(result), &config); err != nil {
		t.Fatalf("parse rendered raw XHTTP proxy: %v", err)
	}
	if len(config.Proxies) != 1 {
		t.Fatalf("rendered proxies = %#v, want one XHTTP proxy", config.Proxies)
	}
	proxy := config.Proxies[0]
	if proxy["type"] != "vless" || proxy["network"] != "xhttp" || proxy["servername"] != "edge.example.com" || proxy["tls"] != true {
		t.Fatalf("XHTTP proxy connection fields changed: %#v", proxy)
	}
	alpn, ok := proxy["alpn"].([]interface{})
	if !ok || len(alpn) != 1 || alpn[0] != "h2" {
		t.Fatalf("XHTTP ALPN = %#v, want [h2]", proxy["alpn"])
	}
	options, ok := proxy["xhttp-opts"].(map[string]interface{})
	if !ok {
		t.Fatalf("xhttp-opts type = %T, want map", proxy["xhttp-opts"])
	}
	want := map[string]interface{}{
		"path": "/upload", "host": "front.example.com", "mode": "packet-up",
		"no-grpc-header": true, "x-padding-bytes": "100-1000", "x-padding-obfs-mode": true,
	}
	for key, value := range want {
		if options[key] != value {
			t.Errorf("xhttp-opts[%q] = %#v, want %#v", key, options[key], value)
		}
	}
	headers, ok := options["headers"].(map[string]interface{})
	if !ok || headers["x-edge"] != "preserve-me" {
		t.Fatalf("XHTTP headers changed: %#v", options["headers"])
	}
	reuseSettings, ok := options["reuse-settings"].(map[string]interface{})
	if !ok || reuseSettings["max-concurrency"] != "16-32" || reuseSettings["max-connections"] != "0" || reuseSettings["h-max-request-times"] != "600-900" {
		t.Fatalf("XHTTP reuse settings changed: %#v", options["reuse-settings"])
	}
	downloadSettings, ok := options["download-settings"].(map[string]interface{})
	if !ok || downloadSettings["path"] != "/download" || downloadSettings["host"] != "download.example.com" {
		t.Fatalf("XHTTP download settings changed: %#v", options["download-settings"])
	}
}

func TestConvertRawClashHTTPProxiesKeepsOnlyH1AndClampsALPN(t *testing.T) {
	service := ClashService{}
	input := []map[string]interface{}{
		{"name": "http-h2", "type": "http", "server": "h2.example", "port": 443, "version": 2, "tls": true, "alpn": []interface{}{"h2"}},
		{"name": "http-h3", "type": "http", "server": "h3.example", "port": 443, "version": 3, "tls": true, "alpn": []interface{}{"h3"}},
		{"name": "http-h1", "type": "http", "server": "h1.example", "port": 443, "version": 1, "tls": true, "alpn": []interface{}{"h2", "h3"}},
		{"name": "http-legacy", "type": "http", "server": "legacy.example", "port": 80},
	}
	result, err := service.ConvertRawClashProxies(input, basicClashConfig)
	if err != nil {
		t.Fatalf("render raw HTTP proxies: %v", err)
	}
	var config struct {
		Proxies []map[string]interface{} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal([]byte(result), &config); err != nil {
		t.Fatalf("parse rendered raw HTTP proxies: %v", err)
	}
	if len(config.Proxies) != 2 || config.Proxies[0]["name"] != "http-h1" || config.Proxies[1]["name"] != "http-legacy" {
		t.Fatalf("raw Clash HTTP variants = %#v, want explicit H1 and legacy only", config.Proxies)
	}
	if got := config.Proxies[0]["alpn"].([]interface{}); len(got) != 1 || got[0] != "http/1.1" {
		t.Fatalf("raw Clash H1 ALPN = %#v, want [http/1.1]", got)
	}
	if got := input[2]["alpn"].([]interface{}); len(got) != 2 || got[0] != "h2" || got[1] != "h3" {
		t.Fatalf("raw proxy input was mutated: %#v", input[2])
	}
}

func TestAggregateJSONPreservesStructuredHTTPAndFallsBackForPlainSource(t *testing.T) {
	var structuredRequests atomic.Int32
	var collisionRequests atomic.Int32
	var plainRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") != "json" {
			t.Errorf("request format = %q, want json", r.URL.Query().Get("format"))
		}
		switch r.URL.Path {
		case "/structured":
			structuredRequests.Add(1)
			w.Header().Set("Subscription-Userinfo", "upload=1; download=2; total=500; expire=900")
			_, _ = w.Write([]byte(`{"outbounds":[
				{"type":"http","tag":"edge","server":"h2.example","server_port":443,"username":"h2-user","password":"h2-pass","version":2,"disable_version_fallback":true,"tls":{"enabled":true,"server_name":"h2.example","alpn":["h2"]}},
				{"type":"http","tag":"h3","server":"h3.example","server_port":443,"username":"h3-user","password":"h3-pass","version":3,"tls":{"enabled":true,"server_name":"h3.example","alpn":["h3"]}},
				{"type":"selector","tag":"remote-selector","outbounds":["edge"]},
				{"type":"urltest","tag":"remote-auto","outbounds":["edge"]},
				{"type":"dns","tag":"remote-dns"},
				{"type":"direct","tag":"direct"},
				{"type":"trojan","tag":"depends-on-skipped-selector","server":"x.example","server_port":443,"password":"secret","detour":"remote-selector"},
				{"type":"trojan","tag":"depends-on-skipped-urltest","server":"x.example","server_port":443,"password":"secret","detour":"remote-auto"},
				{"type":"trojan","tag":"depends-on-skipped-dns","server":"x.example","server_port":443,"password":"secret","detour":"remote-dns"}
			]}`))
		case "/collision":
			collisionRequests.Add(1)
			w.Header().Set("Subscription-Userinfo", "upload=3; download=4; total=600; expire=800")
			_, _ = w.Write([]byte(`{"outbounds":[
				{"type":"http","tag":"edge","server":"other-h2.example","server_port":443,"username":"other-user","password":"other-pass","version":2,"disable_version_fallback":true,"tls":{"enabled":true,"alpn":["h2"]}},
				{"type":"socks","tag":"detour-child","server":"child.example","server_port":1080,"detour":"edge"}
			]}`))
		case "/plain":
			plainRequests.Add(1)
			w.Header().Set("Subscription-Userinfo", "upload=5; download=6; total=700; expire=700")
			// This source ignores format=json and returns the legacy plain-link body.
			_, _ = w.Write([]byte("vless://alice@plain.example:443#plain-node\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	if err := database.InitDB(filepath.Join(t.TempDir(), "aggregate-json.db")); err != nil {
		t.Fatalf("init temporary DB: %v", err)
	}
	baseURL := testInternalSourceURL(server.URL)
	structuredSource := baseURL + "/structured?token=source-token"
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subMode", Value: "master"},
		model.Setting{Key: "subMasterSources", Value: strings.Join([]string{
			structuredSource,
			structuredSource + "&format=clash",
			baseURL + "/collision",
			baseURL + "/plain",
		}, "\n")},
		model.Setting{Key: "subJsonExt", Value: `{"dns":{"servers":[{"type":"local","tag":"local-dns"}],"rules":[]}}`},
		model.Setting{Key: "subUpdates", Value: "24"},
	)

	result, headers, err := (&AggregateService{}).GetAggregate("json", "panel.example")
	if err != nil {
		t.Fatalf("build aggregate JSON: %v", err)
	}
	if structuredRequests.Load() != 1 || collisionRequests.Load() != 1 || plainRequests.Load() != 1 {
		t.Fatalf("source requests = structured:%d collision:%d plain:%d; duplicate source must fetch once", structuredRequests.Load(), collisionRequests.Load(), plainRequests.Load())
	}
	var config struct {
		Outbounds []map[string]interface{} `json:"outbounds"`
	}
	if err := json.Unmarshal([]byte(*result), &config); err != nil {
		t.Fatalf("decode aggregate JSON: %v", err)
	}
	byTag := make(map[string]map[string]interface{})
	for _, outbound := range config.Outbounds {
		byTag[asString(outbound["tag"])] = outbound
	}
	for _, tag := range []string{"edge", "h3", "3.edge", "detour-child", "plain-node"} {
		if byTag[tag] == nil {
			t.Errorf("missing expected outbound tag %q", tag)
		}
	}
	for _, tag := range []string{"remote-selector", "remote-auto", "remote-dns", "depends-on-skipped-selector", "depends-on-skipped-urltest", "depends-on-skipped-dns"} {
		if byTag[tag] != nil {
			t.Errorf("unexpected remote bookkeeping/dependent outbound %q: %#v", tag, byTag[tag])
		}
	}
	for _, test := range []struct {
		tag      string
		version  int
		username string
		password string
		alpn     string
	}{
		{tag: "edge", version: 2, username: "h2-user", password: "h2-pass", alpn: "h2"},
		{tag: "h3", version: 3, username: "h3-user", password: "h3-pass", alpn: "h3"},
	} {
		outbound := byTag[test.tag]
		if outbound["version"] != float64(test.version) || outbound["username"] != test.username || outbound["password"] != test.password {
			t.Errorf("HTTP outbound %q lost version or credentials: %#v", test.tag, outbound)
		}
		tls := outbound["tls"].(map[string]interface{})
		if tls["server_name"] == nil || !jsonValueEquals(tls["alpn"], []interface{}{test.alpn}) {
			t.Errorf("HTTP outbound %q lost TLS settings: %#v", test.tag, tls)
		}
	}
	if got := asString(byTag["detour-child"]["detour"]); got != "3.edge" {
		t.Errorf("collision detour = %q, want remapped tag 3.edge", got)
	}
	if len(headers) == 0 || headers[0] != "upload=9; download=12; total=1800; expire=700" {
		t.Errorf("aggregate usage header = %#v, want each unique source counted once", headers)
	}
}

func TestAggregateClashRenamesSameNameNodesAndKeepsDistinctServers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var proxy string
		switch r.URL.Path {
		case "/north":
			proxy = `{"name":"shared-inbound","type":"socks5","server":"north.example","port":1080}`
		case "/south":
			proxy = `{"name":"shared-inbound","type":"socks5","server":"south.example","port":1080}`
		case "/duplicate":
			proxy = `{"name":"shared-inbound","type":"socks5","server":"north.example","port":1080}`
		default:
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"proxies":[` + proxy + `]}`))
	}))
	defer server.Close()

	if err := database.InitDB(filepath.Join(t.TempDir(), "aggregate-clash-names.db")); err != nil {
		t.Fatalf("init temporary DB: %v", err)
	}
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subMode", Value: "master"},
		model.Setting{Key: "subMasterSources", Value: strings.Join([]string{
			testInternalSourceURL(server.URL) + "/north",
			testInternalSourceURL(server.URL) + "/south",
			testInternalSourceURL(server.URL) + "/duplicate",
		}, "\n")},
		model.Setting{Key: "subUpdates", Value: "24"},
	)

	result, _, err := (&AggregateService{}).GetAggregate("clash", "panel.example")
	if err != nil {
		t.Fatalf("build aggregate Clash subscription: %v", err)
	}
	var config struct {
		Proxies []map[string]interface{} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal([]byte(*result), &config); err != nil {
		t.Fatalf("parse aggregate Clash subscription: %v", err)
	}
	if len(config.Proxies) != 2 {
		t.Fatalf("aggregate proxies = %#v, want both distinct servers while deduplicating exact duplicates", config.Proxies)
	}
	byName := make(map[string]map[string]interface{}, len(config.Proxies))
	for _, proxy := range config.Proxies {
		name := asString(proxy["name"])
		if _, exists := byName[name]; exists {
			t.Fatalf("aggregate contains duplicate Clash proxy name %q", name)
		}
		byName[name] = proxy
	}
	if got := asString(byName["shared-inbound"]["server"]); got != "north.example" {
		t.Errorf("first proxy server = %q, want north.example", got)
	}
	if got := asString(byName["2.shared-inbound"]["server"]); got != "south.example" {
		t.Errorf("renamed proxy server = %q, want south.example", got)
	}
}

func TestAggregateEmptyStructuredJSONDoesNotBecomePlainLinks(t *testing.T) {
	outbounds, structured, err := aggregateJSONOutbounds(`{"outbounds":[]}`)
	if err != nil {
		t.Fatalf("parse empty structured JSON: %v", err)
	}
	if !structured || len(outbounds) != 0 {
		t.Fatalf("empty outbounds parsed as structured=%t nodes=%#v; want structured empty result", structured, outbounds)
	}
	if links := aggregatePlainLinks(`{"outbounds":[]}`); len(links) != 1 {
		t.Fatalf("test input unexpectedly has no raw fallback line: %#v", links)
	}
}

func TestAggregateSkipsFailedSourcesAndReportsStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/broken" {
			http.Error(writer, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		switch request.URL.Query().Get("format") {
		case "clash":
			_, _ = writer.Write([]byte("proxies:\n  - name: first\n    type: socks5\n    server: first.example\n    port: 1080\n"))
		case "json":
			_, _ = writer.Write([]byte(`{"outbounds":[{"type":"socks","tag":"first","server":"first.example","server_port":1080}]}`))
		default:
			_, _ = writer.Write([]byte("vless://first@first.example:443#first\n"))
		}
	}))
	defer server.Close()

	if err := database.InitDB(filepath.Join(t.TempDir(), "aggregate-source-failure.db")); err != nil {
		t.Fatalf("init temporary DB: %v", err)
	}
	baseURL := testInternalSourceURL(server.URL)
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subMode", Value: "master"},
		model.Setting{Key: "subMasterSources", Value: baseURL + "/good\n" + baseURL + "/broken?token=private"},
		model.Setting{Key: "subEncode", Value: "false"},
		model.Setting{Key: "subUpdates", Value: "24"},
	)

	for _, format := range []string{"", "clash", "json"} {
		result, _, err := (&AggregateService{}).GetAggregate(format, "panel.example")
		if err != nil || result == nil || !strings.Contains(*result, "first.example") {
			t.Fatalf("format %q did not return the working source: result=%v, err=%v", format, result != nil, err)
		}
		status := GetAggregateSourceStatus()
		wantFormat := format
		if wantFormat == "" {
			wantFormat = "raw"
		}
		if status == nil || status.Format != wantFormat || len(status.Skipped) != 1 || status.Skipped[0] != (AggregateSourceFailure{Index: 2, Reason: "unavailable"}) {
			t.Fatalf("format %q has incorrect source status: %+v", format, status)
		}
		if status.SourceFingerprint != service.AggregateSourceFingerprint([]string{baseURL + "/good", baseURL + "/broken?token=private"}) {
			t.Fatalf("format %q has incorrect source fingerprint", format)
		}
		encoded, err := json.Marshal(status)
		if err != nil || strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), baseURL) {
			t.Fatalf("format %q leaked source credentials: %s, %v", format, encoded, err)
		}
	}

	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subMasterSources", Value: baseURL + "/broken?token=private"},
	)
	for _, format := range []string{"", "clash", "json"} {
		result, _, err := (&AggregateService{}).GetAggregate(format, "panel.example")
		if result != nil || !errors.Is(err, errUpstreamSubscription) {
			t.Fatalf("all sources failed for %q: result=%v err=%v", format, result != nil, err)
		}
		if strings.Contains(err.Error(), "private") {
			t.Fatalf("format %q leaked source credentials: %v", format, err)
		}
	}
}

func TestAggregateOutboundReferencesRemainValidAcrossCollisionsAndDedup(t *testing.T) {
	var outbounds []map[string]interface{}
	var tags []string
	seenNodes := make(map[string]string)
	seenTags := map[string]struct{}{"proxy": {}, "auto": {}, "direct": {}}
	localDNS := map[string]struct{}{"local-dns": {}}

	base := map[string]interface{}{"type": "socks", "tag": "edge", "server": "same.example", "server_port": 1080}
	if err := appendAggregateOutbounds([]map[string]interface{}{base}, 0, localDNS, &outbounds, &tags, seenNodes, seenTags); err != nil {
		t.Fatalf("append first source: %v", err)
	}
	collision := map[string]interface{}{"type": "socks", "tag": "edge", "server": "other.example", "server_port": 1080}
	child := map[string]interface{}{"type": "socks", "tag": "child", "server": "child.example", "server_port": 1080, "detour": "edge"}
	selectorDependent := map[string]interface{}{"type": "trojan", "tag": "selector-dependent", "server": "x.example", "server_port": 443, "password": "secret", "detour": "remote-selector"}
	dnsDependent := map[string]interface{}{"type": "trojan", "tag": "dns-dependent", "server": "x.example", "server_port": 443, "password": "secret", "detour": "remote-dns"}
	resolverDependent := map[string]interface{}{"type": "socks", "tag": "resolver-dependent", "server": "x.example", "server_port": 1080, "domain_resolver": "unknown-dns"}
	localResolver := map[string]interface{}{"type": "socks", "tag": "local-resolver", "server": "local.example", "server_port": 1080, "domain_resolver": "local-dns"}
	secondSource := []map[string]interface{}{
		collision,
		child,
		selectorDependent,
		dnsDependent,
		resolverDependent,
		localResolver,
		{"type": "selector", "tag": "remote-selector", "outbounds": []string{"edge"}},
		{"type": "dns", "tag": "remote-dns"},
	}
	if err := appendAggregateOutbounds(secondSource, 1, localDNS, &outbounds, &tags, seenNodes, seenTags); err != nil {
		t.Fatalf("append colliding source: %v", err)
	}
	if err := appendAggregateOutbounds([]map[string]interface{}{
		base,
		{"type": "socks", "tag": "dedup-child", "server": "dedup.example", "server_port": 1080, "detour": "edge"},
	}, 2, localDNS, &outbounds, &tags, seenNodes, seenTags); err != nil {
		t.Fatalf("append duplicate source: %v", err)
	}
	duplicateTags := []map[string]interface{}{
		{"type": "socks", "tag": "duplicate", "server": "one.example", "server_port": 1080},
		{"type": "socks", "tag": "duplicate", "server": "two.example", "server_port": 1080},
		{"type": "socks", "tag": "ambiguous-dependent", "server": "child.example", "server_port": 1080, "detour": "duplicate"},
	}
	if err := appendAggregateOutbounds(duplicateTags, 3, localDNS, &outbounds, &tags, seenNodes, seenTags); err != nil {
		t.Fatalf("append ambiguous-tag source: %v", err)
	}

	byTag := make(map[string]map[string]interface{})
	for _, outbound := range outbounds {
		byTag[asString(outbound["tag"])] = outbound
	}
	if byTag["edge"] == nil || byTag["2.edge"] == nil || byTag["child"] == nil || byTag["dedup-child"] == nil || byTag["local-resolver"] == nil {
		t.Fatalf("expected independent, colliding, deduplicated and local-DNS nodes: %#v", byTag)
	}
	if byTag["child"]["detour"] != "2.edge" || byTag["dedup-child"]["detour"] != "edge" {
		t.Fatalf("detours were not remapped: child=%#v dedup-child=%#v", byTag["child"], byTag["dedup-child"])
	}
	for _, tag := range []string{"selector-dependent", "dns-dependent", "resolver-dependent", "ambiguous-dependent"} {
		if byTag[tag] != nil {
			t.Fatalf("node with unavailable or ambiguous dependency %q was retained: %#v", tag, byTag[tag])
		}
	}
	for _, outbound := range outbounds {
		if detour := asString(outbound["detour"]); detour != "" && byTag[detour] == nil {
			t.Errorf("dangling detour %q on %#v", detour, outbound)
		}
	}
}

func TestAggregateOutboundObjectDomainResolverReference(t *testing.T) {
	localResolver := map[string]interface{}{"type": "socks", "tag": "object-resolver", "server": "resolver.example", "server_port": 1080, "domain_resolver": map[string]interface{}{"server": "local-dns"}}
	unknownResolver := map[string]interface{}{"type": "socks", "tag": "unknown-object-resolver", "server": "unknown.example", "server_port": 1080, "domain_resolver": map[string]interface{}{"server": "missing-dns"}}
	var outbounds []map[string]interface{}
	var tags []string
	if err := appendAggregateOutbounds([]map[string]interface{}{localResolver, unknownResolver}, 0, map[string]struct{}{"local-dns": {}}, &outbounds, &tags, make(map[string]string), map[string]struct{}{"proxy": {}, "auto": {}, "direct": {}}); err != nil {
		t.Fatalf("append object resolver outbounds: %v", err)
	}
	if len(outbounds) != 1 || asString(outbounds[0]["tag"]) != "object-resolver" {
		t.Fatalf("object resolver references were not filtered correctly: %#v", outbounds)
	}
	resolver, ok := outbounds[0]["domain_resolver"].(map[string]interface{})
	if !ok || resolver["server"] != "local-dns" {
		t.Fatalf("object resolver configuration was not preserved: %#v", outbounds[0]["domain_resolver"])
	}
}

func TestAggregateJSONSkipsInvalidOutboundAndHEADMatchesGET(t *testing.T) {
	gin.SetMode(gin.TestMode)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"outbounds":[
			{"type":"socks","tag":"healthy","server":"healthy.example","server_port":1080},
			{"type":"http","tag":"invalid-http3","server":"broken.example","server_port":443,"version":3,"tls":{"enabled":true},"headers":{"Host":["broken.example"]}}
		]}`))
	}))
	defer server.Close()
	if err := database.InitDB(filepath.Join(t.TempDir(), "aggregate-invalid-node.db")); err != nil {
		t.Fatalf("init temporary DB: %v", err)
	}
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subMode", Value: "master"},
		model.Setting{Key: "subMasterSources", Value: testInternalSourceURL(server.URL)},
	)
	router := gin.New()
	NewSubHandler(router.Group("/sub"))
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(method, "/sub/aggregate?format=json", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body=%q", method, response.Code, response.Body.String())
		}
		if method == http.MethodGet && (!strings.Contains(response.Body.String(), "healthy.example") || strings.Contains(response.Body.String(), "invalid-http3")) {
			t.Fatalf("GET did not retain only the valid outbound: %s", response.Body.String())
		}
	}
}

func TestAddOthersWithConfigPreservesObjectDefaultDomainResolver(t *testing.T) {
	config := map[string]interface{}{}
	if err := (&JsonService{}).addOthersWithConfig(&config, `{"default_domain_resolver":{"server":"local-dns"}}`); err != nil {
		t.Fatalf("add JSON extension: %v", err)
	}
	route, ok := config["route"].(map[string]interface{})
	if !ok {
		t.Fatalf("route has type %T, want object", config["route"])
	}
	resolver, ok := route["default_domain_resolver"].(map[string]interface{})
	if !ok || resolver["server"] != "local-dns" {
		t.Fatalf("object default domain resolver was not preserved: %#v", route["default_domain_resolver"])
	}
}

func TestAggregateOutboundDirectDetoursRequireSourceLocalTargets(t *testing.T) {
	edge := map[string]interface{}{"type": "socks", "tag": "edge", "server": "edge.example", "server_port": 1080}
	child := map[string]interface{}{"type": "socks", "tag": "child", "server": "child.example", "server_port": 1080, "detour": "direct"}
	grandchild := map[string]interface{}{"type": "socks", "tag": "grandchild", "server": "grandchild.example", "server_port": 1080, "detour": "child"}
	tests := []struct {
		name     string
		source   []map[string]interface{}
		want     []map[string]interface{}
		wantTags []string
	}{
		{
			name: "proxy named direct is renamed and referenced",
			source: []map[string]interface{}{
				child,
				{"type": "socks", "tag": "direct", "server": "proxy.example", "server_port": 1080},
				grandchild,
			},
			want: []map[string]interface{}{
				{"type": "socks", "tag": "child", "server": "child.example", "server_port": 1080, "detour": "1.direct"},
				{"type": "socks", "tag": "1.direct", "server": "proxy.example", "server_port": 1080},
				grandchild,
			},
			wantTags: []string{"child", "1.direct", "grandchild"},
		},
		{
			name: "custom direct and its dependent chain are omitted",
			source: []map[string]interface{}{
				edge,
				grandchild,
				child,
				{"type": "direct", "tag": "direct", "bind_interface": "source-only", "routing_mark": 42},
			},
			want:     []map[string]interface{}{edge},
			wantTags: []string{"edge"},
		},
		{
			name:     "missing direct cannot bind to generated direct",
			source:   []map[string]interface{}{edge, grandchild, child},
			want:     []map[string]interface{}{edge},
			wantTags: []string{"edge"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var outbounds []map[string]interface{}
			var tags []string
			seenNodes := make(map[string]string)
			seenTags := map[string]struct{}{"proxy": {}, "auto": {}, "direct": {}}
			if err := appendAggregateOutbounds(test.source, 0, nil, &outbounds, &tags, seenNodes, seenTags); err != nil {
				t.Fatalf("append source: %v", err)
			}
			if !jsonValueEquals(outbounds, test.want) || !jsonValueEquals(tags, test.wantTags) {
				t.Fatalf("outbounds=%#v tags=%#v, want outbounds=%#v tags=%#v", outbounds, tags, test.want, test.wantTags)
			}
		})
	}
}

func TestAggregateOutboundDetourChainsRemainIndependentAcrossSources(t *testing.T) {
	child := map[string]interface{}{"type": "socks", "tag": "child", "server": "child.example", "server_port": 1080, "detour": "edge"}
	grandchild := map[string]interface{}{"type": "socks", "tag": "grandchild", "server": "grandchild.example", "server_port": 1080, "detour": "child"}
	shared := map[string]interface{}{"type": "socks", "tag": "shared", "server": "shared.example", "server_port": 1080}
	firstEdge := map[string]interface{}{"type": "socks", "tag": "edge", "server": "first.example", "server_port": 1080}
	secondEdge := map[string]interface{}{"type": "socks", "tag": "edge", "server": "second.example", "server_port": 1080}
	sharedChild := map[string]interface{}{"type": "socks", "tag": "shared-child", "server": "shared-child.example", "server_port": 1080, "detour": "shared"}
	sources := [][]map[string]interface{}{
		{firstEdge, child, grandchild, shared},
		{secondEdge, child, grandchild, shared, sharedChild},
	}
	var outbounds []map[string]interface{}
	var tags []string
	seenNodes := make(map[string]string)
	seenTags := map[string]struct{}{"proxy": {}, "auto": {}, "direct": {}}
	for index, source := range sources {
		if err := appendAggregateOutbounds(source, index, nil, &outbounds, &tags, seenNodes, seenTags); err != nil {
			t.Fatalf("append source %d: %v", index+1, err)
		}
	}
	want := []map[string]interface{}{
		firstEdge, child, grandchild, shared,
		{"type": "socks", "tag": "2.edge", "server": "second.example", "server_port": 1080},
		{"type": "socks", "tag": "2.child", "server": "child.example", "server_port": 1080, "detour": "2.edge"},
		{"type": "socks", "tag": "2.grandchild", "server": "grandchild.example", "server_port": 1080, "detour": "2.child"},
		sharedChild,
	}
	wantTags := []string{"edge", "child", "grandchild", "shared", "2.edge", "2.child", "2.grandchild", "shared-child"}
	if !jsonValueEquals(outbounds, want) || !jsonValueEquals(tags, wantTags) {
		t.Fatalf("outbounds=%#v tags=%#v, want outbounds=%#v tags=%#v", outbounds, tags, want, wantTags)
	}
}

func jsonValueEquals(value interface{}, want interface{}) bool {
	left, leftErr := json.Marshal(value)
	right, rightErr := json.Marshal(want)
	return leftErr == nil && rightErr == nil && string(left) == string(right)
}

func TestAggregateSourceKeyDeduplicatesFormatVariants(t *testing.T) {
	first := "https://example.invalid/profile?token=private&format=clash"
	second := "https://example.invalid/profile?format=json&token=private"
	if got, want := aggregateSourceKey(first), aggregateSourceKey(second); got != want {
		t.Fatalf("source keys differ for format variants: %q != %q", got, want)
	}
	parsed, err := url.Parse(aggregateSourceKey(first))
	if err != nil {
		t.Fatalf("parse canonical key: %v", err)
	}
	if parsed.Query().Get("token") != "private" || parsed.Query().Get("format") != "" {
		t.Fatalf("canonical source key lost unrelated query values: %s", parsed.Redacted())
	}
}

func TestAggregateJSONKeepsMasqueClientEndpointAndDeduplicatesSource(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{
			"outbounds": [
				{"type":"http","tag":"http-proxy","server":"proxy.example","server_port":8080},
				{"type":"selector","tag":"upstream-selector","outbounds":["http-proxy","masque-client"]}
			],
			"endpoints": [
				{"type":"masque-client","tag":"masque-client","server":"masque.example","server_port":443,"detour":"http-proxy"},
				{"type":"masque-server","tag":"remote-masque-server","listen":"127.0.0.1","listen_port":4443}
			]
		}`))
	}))
	defer server.Close()

	if err := database.InitDB(filepath.Join(t.TempDir(), "aggregate-masque.db")); err != nil {
		t.Fatalf("init temporary DB: %v", err)
	}
	source := testInternalSourceURL(server.URL) + "/profile?token=source-token"
	seedSubscriptionTestSettings(t,
		model.Setting{Key: "subMode", Value: "master"},
		model.Setting{Key: "subMasterSources", Value: strings.Join([]string{source, source}, "\n")},
		model.Setting{Key: "subJsonExt", Value: `{"dns":{"servers":[{"type":"local","tag":"local-dns"}],"rules":[]}}`},
		model.Setting{Key: "subUpdates", Value: "24"},
	)

	result, _, err := (&AggregateService{}).GetAggregate("json", "panel.example")
	if err != nil {
		t.Fatalf("build aggregate JSON: %v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("upstream requests = %d, want one for duplicate source entries", requests.Load())
	}
	var config struct {
		Outbounds []map[string]interface{} `json:"outbounds"`
		Endpoints []map[string]interface{} `json:"endpoints"`
	}
	if err := json.Unmarshal([]byte(*result), &config); err != nil {
		t.Fatalf("decode aggregate JSON: %v", err)
	}
	byTag := make(map[string]map[string]interface{}, len(config.Outbounds))
	for _, outbound := range config.Outbounds {
		tag := asString(outbound["tag"])
		byTag[tag] = outbound
		if outbound["type"] == "masque-client" || outbound["type"] == "masque-server" {
			t.Errorf("MASQUE endpoint leaked into outbounds: %#v", outbound)
		}
	}
	if byTag["http-proxy"] == nil || byTag["http-proxy"]["type"] != "http" {
		t.Fatalf("HTTP outbound was not retained: %#v", byTag)
	}
	selector := byTag["proxy"]
	if selector == nil || selector["type"] != "selector" {
		t.Fatalf("generated selector is missing: %#v", selector)
	}
	var hasMasqueClient bool
	for _, member := range selector["outbounds"].([]interface{}) {
		if member == "masque-client" {
			hasMasqueClient = true
		}
	}
	if !hasMasqueClient {
		t.Fatalf("generated selector lost MASQUE endpoint tag: %#v", selector["outbounds"])
	}
	if len(config.Endpoints) != 1 || config.Endpoints[0]["type"] != "masque-client" {
		t.Fatalf("aggregated endpoints = %#v, want only the MASQUE client endpoint", config.Endpoints)
	}
	endpoint := config.Endpoints[0]
	if got := asString(endpoint["tag"]); got != "masque-client" {
		t.Errorf("MASQUE client endpoint tag = %q, want masque-client", got)
	}
	if got := asString(endpoint["detour"]); got != "http-proxy" || byTag[got] == nil {
		t.Errorf("MASQUE client detour = %q, want existing HTTP outbound http-proxy", got)
	}
}

func TestAggregateSourceAvoidsOwnTaggedFeed(t *testing.T) {
	const self = "https://panel.example/sub/aggregate?key=x"
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://panel.example/sub/aggregate/?format=json", true},
		{"https://PANEL.example:443/sub/aggregate/12.sig?format=clash#label", true},
		{"https://panel.example/sub/%61ggregate/12.sig/", true},
		{"https://panel.example:444/sub/aggregate/12.sig", false},
		{"https://other.example/sub/aggregate/12.sig", false},
		{"https://panel.example/sub/aggregate2", false},
		{"https://panel.example/sub/alice", false},
		{"https://panel.example/sub/aggregate/other/feed", false},
	} {
		if sameSubscriptionSource(tc.url, self) != tc.want {
			t.Errorf("unexpected source match for %s", tc.url)
		}
	}
}
