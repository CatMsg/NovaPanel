package sub

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"gopkg.in/yaml.v3"
)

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
		Type: "vless", Tag: "edge", TlsId: 1,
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
