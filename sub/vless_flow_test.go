package sub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/util"
	"gopkg.in/yaml.v3"
)

func TestMihomoCDNECHSubscription(t *testing.T) {
	inbound := &model.Inbound{
		Type: "vless", Tag: "cdn-ech", TlsId: 1,
		Options: json.RawMessage(`{"listen_port":443,"transport":{"type":"ws","path":"/ws","headers":{"Host":"node.example"}}}`),
		Addrs:   json.RawMessage(`[{"server":"192.0.2.1","server_port":443}]`),
		OutJson: json.RawMessage(`{}`),
		Tls: &model.Tls{Server: json.RawMessage(`{"enabled":true,"server_name":"node.example"}`),
			Client: json.RawMessage(`{"utls":{"enabled":true,"fingerprint":"safari"},"ech":{"enabled":true,"query_server_name":"node.example"}}`)},
	}
	if err := util.FillOutJson(inbound, "node.example"); err != nil {
		t.Fatal(err)
	}
	nodes, _, err := (&JsonService{}).getOutbounds(json.RawMessage(`{"vless":{"uuid":"a2cdc14a-4c54-4781-9c14-3736bc1e8945"}}`), []*model.Inbound{inbound}, "clash")
	if err != nil {
		t.Fatal(err)
	}
	profile, err := (&ClashService{}).ConvertToClashMeta(nodes, "mode: rule\nrules:\n  - MATCH,cdn-ech\n")
	if err != nil {
		t.Fatal(err)
	}
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") != "clash" {
			http.Error(w, "expected Clash format", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(profile))
	}))
	defer source.Close()
	svc := &AggregateService{}
	proxies, usage, err := svc.collectAggregateClashProxiesSnapshot(context.Background(), aggregateLocalSnapshot{
		sources: []string{testInternalSourceURL(source.URL) + "/sub"},
	})
	if err != nil {
		t.Fatal(err)
	}
	combined, _, err := svc.buildAggregateClashProxies(proxies, usage, "mode: rule\nrules:\n  - MATCH,cdn-ech\n", 1)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"ordinary": profile, "aggregate": *combined} {
		t.Run(name, func(t *testing.T) { checkMihomoCDNECH(t, data) })
	}
}

func checkMihomoCDNECH(t *testing.T, profile string) {
	t.Helper()
	var parsed struct {
		Proxies []struct {
			Fingerprint string `yaml:"client-fingerprint"`
			Server      string `yaml:"server"`
			SNI         string `yaml:"servername"`
			ECH         struct {
				Enable bool   `yaml:"enable"`
				Query  string `yaml:"query-server-name"`
				Config string `yaml:"config"`
			} `yaml:"ech-opts"`
		} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal([]byte(profile), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Proxies) != 1 {
		t.Fatalf("unexpected proxies: %s", profile)
	}
	p := parsed.Proxies[0]
	if p.Fingerprint != "safari" || p.Server != "192.0.2.1" || p.SNI != "node.example" || !p.ECH.Enable || p.ECH.Query != "node.example" || p.ECH.Config != "" {
		t.Fatalf("incorrect CDN ECH profile: %s", profile)
	}
	if binary := os.Getenv("NOVAPANEL_MIHOMO_TEST_BINARY"); binary != "" {
		dir := t.TempDir()
		path := filepath.Join(dir, "clash.yaml")
		if err := os.WriteFile(path, []byte(profile), 0600); err != nil {
			t.Fatal(err)
		}
		if output, err := exec.Command(binary, "-t", "-d", dir, "-f", path).CombinedOutput(); err != nil {
			t.Fatalf("Mihomo rejected CDN ECH config: %v: %s", err, output)
		}
	}
}

func TestMihomoVLESSIPv6GeneratedNodeAcceptedByBinary(t *testing.T) {
	binary := os.Getenv("NOVAPANEL_MIHOMO_TEST_BINARY")
	if binary == "" {
		t.Skip("requires Mihomo binary")
	}
	inbound := &model.Inbound{Type: "vless", Tag: "ipv6", TlsId: 1,
		Options: json.RawMessage(`{"transport":{"type":"ws"}}`),
		Addrs:   json.RawMessage(`[{"server":"[::1]","server_port":8443}]`),
		OutJson: json.RawMessage(`{"type":"vless","tag":"ipv6","tls":{"enabled":true,"server_name":"localhost"},"transport":{"type":"ws","path":"/ws","headers":{"Host":"localhost"}}}`)}
	nodes, _, err := (&JsonService{}).getOutbounds(json.RawMessage(`{"vless":{"uuid":"a2cdc14a-4c54-4781-9c14-3736bc1e8945"}}`), []*model.Inbound{inbound})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := (&ClashService{}).ConvertToClashMeta(nodes, "mode: rule\nrules:\n  - MATCH,ipv6\n")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "clash.yaml")
	if err := os.WriteFile(path, []byte(profile), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(binary, "-t", "-d", dir, "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("Mihomo rejected generated IPv6 configuration: %v: %s", err, output)
	}
}

func TestLegacyNaiveIPv6Normalization(t *testing.T) {
	encode := func(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) }
	legacy := "http2://" + encode("user:pass@2001:db8::1:8443") + "?peer=edge.example#node"
	want := "http2://" + encode("user:pass@[2001:db8::1]:8443") + "?peer=edge.example#node"
	if got := normalizeLegacyIPv6Link(legacy); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := normalizeLegacyIPv6Link("http3://" + encode("user:pass@2001:db8::1:8443")); got != "http3://"+encode("user:pass@[2001:db8::1]:8443") {
		t.Fatalf("HTTP/3 legacy IPv6 normalization = %q", got)
	}
	legacyWithAt := "http2://" + encode("user:pa@ss@2001:db8::1:8443") + "?peer=edge.example#node"
	wantWithAt := "http2://" + encode("user:pa@ss@[2001:db8::1]:8443") + "?peer=edge.example#node"
	if got := normalizeLegacyIPv6Link(legacyWithAt); got != wantWithAt {
		t.Fatalf("password containing @: got %q, want %q", got, wantWithAt)
	}
	for _, input := range []string{want, "http2://invalid%encoding#node", "http2://" + encode("user:pass@example.com:8443") + "#node"} {
		if got := normalizeLegacyIPv6Link(input); got != input {
			t.Fatalf("changed %q to %q", input, got)
		}
	}
}

func TestSubscriptionLinkInputErrors(t *testing.T) {
	svc := &LinkService{}
	for _, input := range []*json.RawMessage{nil, new(json.RawMessage)} {
		if links, err := svc.GetLinksContext(context.Background(), input, "all", ""); err != nil || len(links) != 0 {
			t.Fatalf("empty input: links=%v err=%v", links, err)
		}
	}
	invalid := json.RawMessage(`[{`)
	if _, err := svc.GetLinksContext(context.Background(), &invalid, "all", ""); err == nil {
		t.Fatal("invalid subscription links should return an error")
	}
}

func TestShadowsocksMissingUserCredentialsReturnsError(t *testing.T) {
	for _, method := range []string{"aes-256-gcm", "2022-blake3-aes-128-gcm"} {
		inbound := &model.Inbound{Type: "shadowsocks", Tag: "ss", Options: json.RawMessage(`{"method":"` + method + `"}`), Addrs: json.RawMessage(`[]`), OutJson: json.RawMessage(`{"type":"shadowsocks","tag":"ss","server":"example.com","server_port":443}`)}
		if _, _, err := (&JsonService{}).getOutbounds(json.RawMessage(`{}`), []*model.Inbound{inbound}); err == nil {
			t.Errorf("method %s: expected missing credentials error", method)
		}
	}
}

func TestClashMalformedOptionalTransportDoesNotPanic(t *testing.T) {
	for _, tc := range []struct {
		name           string
		tls, transport map[string]interface{}
		wantErr        bool
	}{
		{"empty options", map[string]interface{}{"enabled": true, "reality": map[string]interface{}{}, "ech": map[string]interface{}{}}, map[string]interface{}{"type": "http", "path": []interface{}{}, "host": []interface{}{}}, false},
		{"invalid ECH entry", map[string]interface{}{"enabled": true, "ech": map[string]interface{}{"enabled": true, "config": []interface{}{"BEGIN", 123, "END"}}}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outbounds := []map[string]interface{}{{"type": "vless", "tag": "edge", "server": "example.com", "server_port": 443, "uuid": "id", "tls": tc.tls, "transport": tc.transport}}
			_, err := (&ClashService{}).ConvertToClashMeta(&outbounds, basicClashConfig)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

func TestClashECHExportsConfigAndDNSQueryName(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		ech                   map[string]interface{}
		wantConfig, wantQuery string
		wantError             bool
	}{
		{"dns", map[string]interface{}{"enabled": true, "query_server_name": "edge.example"}, "", "edge.example", false},
		{"inline", map[string]interface{}{"enabled": true, "config": []interface{}{"-----BEGIN ECH CONFIGS-----", "YWJj", "-----END ECH CONFIGS-----"}}, "YWJj", "", false},
		{"bad pem", map[string]interface{}{"enabled": true, "config": []interface{}{"invalid"}}, "", "", true},
		{"server path", map[string]interface{}{"enabled": true, "config_path": "/tmp/ech.pem"}, "", "", true},
		{"empty inline and server path", map[string]interface{}{"enabled": true, "config": []interface{}{}, "config_path": "/tmp/ech.pem"}, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes := []map[string]interface{}{{"type": "vless", "tag": "edge", "server": "edge.example", "server_port": 443, "uuid": "id", "tls": map[string]interface{}{"enabled": true, "ech": tc.ech}}}
			out, err := (&ClashService{}).ConvertToClashMeta(&nodes, basicClashConfig)
			if (err != nil) != tc.wantError {
				t.Fatalf("error=%v", err)
			}
			if err != nil {
				return
			}
			var parsed struct {
				Proxies []struct {
					ECH struct {
						Enable bool   `yaml:"enable"`
						Config string `yaml:"config"`
						Query  string `yaml:"query-server-name"`
					} `yaml:"ech-opts"`
				} `yaml:"proxies"`
			}
			if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
				t.Fatal(err)
			}
			if len(parsed.Proxies) != 1 || !parsed.Proxies[0].ECH.Enable || parsed.Proxies[0].ECH.Config != tc.wantConfig || parsed.Proxies[0].ECH.Query != tc.wantQuery {
				t.Fatalf("unexpected ECH output: %s", out)
			}
		})
	}
}

func TestLegacyIPv6LinksNormalizeLocalOnly(t *testing.T) {
	links := json.RawMessage(`[{"type":"local","uri":"vless://id@2001:db8::1:8443?security=tls#local"},{"type":"external","uri":"vless://id@2001:db8::1:8443?security=tls#external"},{"type":"local","uri":"vless://id@[2001:db8::2]:8443#valid"},{"type":"local","uri":"vless://id@example.com:8443#domain"}]`)
	got, err := (&LinkService{}).GetLinksContext(context.Background(), &links, "all", "")
	if err != nil || len(got) != 4 {
		t.Fatalf("links: %v, %v", got, err)
	}
	want := []string{"vless://id@[2001:db8::1]:8443?security=tls#local", "vless://id@2001:db8::1:8443?security=tls#external", "vless://id@[2001:db8::2]:8443#valid", "vless://id@example.com:8443#domain"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("link %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestManagedVLESSFlowInJSONAndClash(t *testing.T) {
	const vision = "xtls-rprx-vision"
	for _, tc := range []struct {
		name, options, transport, legacy, addressTLS, wantFlow string
		wantNetwork                                            string
	}{
		{"legacy WS user and outbound template", `{"transport":{"type":"ws"}}`, `,"transport":{"type":"ws","path":"/ws","headers":{"host":["ws.edge.example"],"X-Example":"value","X-Blank":" "},"max_early_data":2048,"early_data_header_name":"Sec-WebSocket-Protocol"}`, vision, "", "", "ws"},
		{"explicit no Flow overrides legacy", `{"flow":""}`, "", vision, "", "", ""},
		{"explicit Vision on direct TLS", `{"flow":"xtls-rprx-vision"}`, "", "", "", vision, ""},
		{"unset direct TLS does not inherit Vision", `{}`, "", vision, "", "", ""},
		{"explicit Vision on gRPC is omitted", `{"flow":"xtls-rprx-vision","transport":{"type":"grpc"}}`, `,"transport":{"type":"grpc","service_name":"grpc"}`, "", "", "", "grpc"},
		{"address disables TLS", `{"flow":"xtls-rprx-vision"}`, "", "", `,"tls":{"enabled":false}`, "", ""},
		{"unset WS headers and early data are omitted", `{"transport":{"type":"ws"}}`, `,"transport":{"type":"ws","path":"/ws","headers":{"Host":""},"max_early_data":0,"early_data_header_name":""}`, "", "", "", "ws"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inbound := &model.Inbound{
				Type: "vless", Tag: "edge", TlsId: 1,
				Options: json.RawMessage(tc.options),
				Addrs:   json.RawMessage(`[{"server":"edge.example","server_port":8443` + tc.addressTLS + `}]`),
				OutJson: json.RawMessage(`{"type":"vless","tag":"edge","flow":"stale-template-value","tls":{"enabled":true,"server_name":"edge.example"}` + tc.transport + `}`),
			}
			client := json.RawMessage(`{"vless":{"uuid":"test-id","flow":"` + tc.legacy + `"}}`)
			outbounds, _, err := (&JsonService{}).getOutbounds(client, []*model.Inbound{inbound})
			if err != nil || len(*outbounds) != 1 {
				t.Fatalf("expected one outbound, got %v, %v", outbounds, err)
			}
			checkFlow := func(format string, node map[string]interface{}) {
				t.Helper()
				if flow, exists := node["flow"]; exists != (tc.wantFlow != "") || (exists && flow != tc.wantFlow) {
					t.Errorf("%s flow = %v (present: %t), want %q (omitted if empty)", format, flow, exists, tc.wantFlow)
				}
			}
			checkFlow("JSON", (*outbounds)[0])
			clash, err := (&ClashService{}).ConvertToClashMeta(outbounds, basicClashConfig)
			if err != nil {
				t.Fatal(err)
			}
			var config struct {
				Proxies []map[string]interface{} `yaml:"proxies"`
			}
			if err := yaml.Unmarshal([]byte(clash), &config); err != nil || len(config.Proxies) != 1 {
				t.Fatalf("expected one proxy: %v, %v", config.Proxies, err)
			}
			checkFlow("Clash", config.Proxies[0])
			if tc.wantNetwork != "" && config.Proxies[0]["network"] != tc.wantNetwork {
				t.Errorf("Clash network = %v, want %q", config.Proxies[0]["network"], tc.wantNetwork)
			}
			if tc.wantNetwork == "ws" {
				opts, _ := config.Proxies[0]["ws-opts"].(map[string]interface{})
				if opts["path"] != "/ws" {
					t.Fatalf("unexpected WS path: %v", opts["path"])
				}
				if tc.legacy == "" {
					if len(opts) != 1 {
						t.Errorf("empty WS options should be omitted: %v", opts)
					}
					return
				}
				headers, _ := opts["headers"].(map[string]interface{})
				if len(headers) != 2 || headers["Host"] != "ws.edge.example" || headers["X-Example"] != "value" {
					t.Errorf("unexpected exported WS headers: %v", headers)
				}
				if opts["max-early-data"] != 2048 || opts["early-data-header-name"] != "Sec-WebSocket-Protocol" {
					t.Errorf("unexpected WS early data options: %v", opts)
				}
			}
		})
	}
}

func TestManagedVLESSIPv6InJSONAndClash(t *testing.T) {
	inbound := &model.Inbound{
		Type: "vless", Tag: "edge", TlsId: 1,
		Options: json.RawMessage(`{"transport":{"type":"ws"}}`),
		Addrs:   json.RawMessage(`[{"server":"[2001:db8::1]","server_port":8443}]`),
		OutJson: json.RawMessage(`{"type":"vless","tag":"edge","tls":{"enabled":true,"server_name":"edge.example"},"transport":{"type":"ws","path":"/ws","headers":{"Host":"edge.example"}}}`),
	}
	outbounds, _, err := (&JsonService{}).getOutbounds(json.RawMessage(`{"vless":{"uuid":"test-id"}}`), []*model.Inbound{inbound})
	if err != nil || len(*outbounds) != 1 {
		t.Fatalf("outbounds: %v, %v", outbounds, err)
	}
	if got := (*outbounds)[0]["server"]; got != "2001:db8::1" {
		t.Fatalf("JSON server: %v", got)
	}
	clash, err := (&ClashService{}).ConvertToClashMeta(outbounds, basicClashConfig)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Proxies []map[string]interface{} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal([]byte(clash), &config); err != nil || len(config.Proxies) != 1 {
		t.Fatalf("Clash: %v, %v", config.Proxies, err)
	}
	if got := config.Proxies[0]["server"]; got != "2001:db8::1" {
		t.Fatalf("Clash server: %v", got)
	}
}

func TestManagedVLESSLinkUpdatesStoredFlowAndHost(t *testing.T) {
	const saved = "vless://test-id@edge.example:8443?security=tls&type=ws&path=%2Fws&flow=xtls-rprx-vision#edge"
	if err := database.InitDB(filepath.Join(t.TempDir(), "vless-links.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	if sqlDB, err := db.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	inbound := model.Inbound{
		Type: "vless", Tag: "edge",
		Options: json.RawMessage(`{"transport":{"type":"ws","headers":{"Host":"ws.edge.example"}}}`),
	}
	if err := db.Create(&inbound).Error; err != nil {
		t.Fatal(err)
	}
	ids, err := json.Marshal([]uint{inbound.Id})
	if err != nil {
		t.Fatal(err)
	}
	links, err := json.Marshal([]Link{
		{Type: "local", Remark: "edge", Uri: saved},
		{Type: "external", Remark: "edge", Uri: saved},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := model.Client{Inbounds: ids, Links: links}
	if err := filterExcludedInboundLinks(&client); err != nil {
		t.Fatal(err)
	}
	var got []Link
	if err := json.Unmarshal(client.Links, &got); err != nil || len(got) != 2 {
		t.Fatalf("expected two links, got %v, %v", got, err)
	}
	if got[1].Uri != saved {
		t.Fatal("rewrote external link")
	}
	link, err := url.Parse(got[0].Uri)
	if err != nil {
		t.Fatal(err)
	}
	query := link.Query()
	if query.Has("flow") || query.Get("host") != "ws.edge.example" || query.Get("path") != "/ws" {
		t.Errorf("unexpected managed link options: %v", query)
	}
}
