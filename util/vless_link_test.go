package util

import (
	"encoding/base64"
	"net/url"
	"testing"
)

func TestVLESSLinkFlowAndWebSocketEarlyDataOptions(t *testing.T) {
	tests := []struct {
		name           string
		userConfig     map[string]interface{}
		inbound        map[string]interface{}
		wantFlow       string
		wantEarlyData  string
		wantHeaderName string
	}{
		{
			name:       "explicit empty inbound flow suppresses old client default",
			userConfig: map[string]interface{}{"uuid": "user-id", "flow": "xtls-rprx-vision"},
			inbound: map[string]interface{}{
				"flow":      "",
				"transport": map[string]interface{}{"type": "ws", "path": "/ws"},
			},
		},
		{
			name:       "legacy WS inbound excludes the saved user flow",
			userConfig: map[string]interface{}{"uuid": "user-id", "flow": "xtls-rprx-vision"},
			inbound: map[string]interface{}{
				"transport": map[string]interface{}{"type": "ws", "path": "/ws"},
			},
		},
		{
			name:       "unset direct TLS inbound ignores old user Flow",
			userConfig: map[string]interface{}{"uuid": "user-id", "flow": "xtls-rprx-vision"},
		},
		{
			name:       "explicit direct TLS Vision overrides the user config",
			userConfig: map[string]interface{}{"uuid": "user-id"},
			inbound:    map[string]interface{}{"flow": "xtls-rprx-vision"},
			wantFlow:   "xtls-rprx-vision",
		},
		{
			name:       "WS includes early data but not Vision",
			userConfig: map[string]interface{}{"uuid": "user-id"},
			inbound: map[string]interface{}{
				"flow": "xtls-rprx-vision",
				"transport": map[string]interface{}{
					"type": "ws", "path": "/ws", "max_early_data": float64(2048),
					"early_data_header_name": "Sec-WebSocket-Protocol",
				},
			},
			wantEarlyData: "2048", wantHeaderName: "Sec-WebSocket-Protocol",
		},
		{
			name:       "zero and blank early data values are omitted",
			userConfig: map[string]interface{}{"uuid": "user-id"},
			inbound: map[string]interface{}{
				"flow": "",
				"transport": map[string]interface{}{
					"type": "ws", "path": "/ws", "max_early_data": float64(0),
					"early_data_header_name": " ",
				},
			},
		},
	}

	tls := map[string]interface{}{"enabled": true, "server_name": "example.com"}
	address := []map[string]interface{}{{
		"server": "example.com", "server_port": float64(443), "remark": "test", "tls": tls,
	}}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			links := vlessLink(test.userConfig, test.inbound, address, true)
			if len(links) != 1 {
				t.Fatalf("got %d links, want 1", len(links))
			}
			parsed, err := url.Parse(links[0])
			if err != nil {
				t.Fatalf("parse generated link: %v", err)
			}
			query := parsed.Query()
			if query.Has("flow") != (test.wantFlow != "") {
				t.Fatalf("unexpected flow parameter presence in %s", links[0])
			}
			if got := query.Get("flow"); got != test.wantFlow {
				t.Fatalf("flow query = %q, want %q in %s", got, test.wantFlow, links[0])
			}
			if got := query.Get("ed"); got != test.wantEarlyData {
				t.Fatalf("ed query = %q, want %q in %s", got, test.wantEarlyData, links[0])
			}
			if got := query.Get("eh"); got != test.wantHeaderName {
				t.Fatalf("eh query = %q, want %q in %s", got, test.wantHeaderName, links[0])
			}
		})
	}
}

func TestGetOutboundVLESSOmitsEmptyOptionalOptions(t *testing.T) {
	tests := []struct {
		name           string
		uri            string
		wantFlow       string
		wantEarlyData  int
		wantHeaderName string
	}{
		{
			name: "empty flow and early data are omitted",
			uri:  "vless://user-id@example.com:443?type=ws&flow=&ed=0&eh=%20",
		},
		{
			name:           "configured flow and early data are restored",
			uri:            "vless://user-id@example.com:443?type=ws&flow=xtls-rprx-vision&ed=2048&eh=Sec-WebSocket-Protocol",
			wantFlow:       "xtls-rprx-vision",
			wantEarlyData:  2048,
			wantHeaderName: "Sec-WebSocket-Protocol",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, _, err := GetOutbound(test.uri, 0)
			if err != nil {
				t.Fatalf("parse VLESS URI: %v", err)
			}
			if flow, exists := (*got)["flow"]; exists {
				if flow != test.wantFlow || test.wantFlow == "" {
					t.Fatalf("flow = %#v, want optional value %q", flow, test.wantFlow)
				}
			} else if test.wantFlow != "" {
				t.Fatalf("flow missing, want %q", test.wantFlow)
			}
			transport, ok := (*got)["transport"].(map[string]interface{})
			if !ok {
				t.Fatalf("transport has unexpected type: %#v", (*got)["transport"])
			}
			if value, exists := transport["max_early_data"]; exists {
				if value != test.wantEarlyData || test.wantEarlyData == 0 {
					t.Fatalf("max_early_data = %#v, want %d or omitted", value, test.wantEarlyData)
				}
			} else if test.wantEarlyData != 0 {
				t.Fatalf("max_early_data missing, want %d", test.wantEarlyData)
			}
			if value, exists := transport["early_data_header_name"]; exists {
				if value != test.wantHeaderName || test.wantHeaderName == "" {
					t.Fatalf("early_data_header_name = %#v, want %q or omitted", value, test.wantHeaderName)
				}
			} else if test.wantHeaderName != "" {
				t.Fatalf("early_data_header_name missing, want %q", test.wantHeaderName)
			}
		})
	}
}

func TestWebSocketJSONTransportDoesNotInventEarlyDataHeader(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte(`{"net":"ws","type":"","host":"","path":"/"}`))
	got, _, err := GetOutbound("vmess://"+data, 0)
	if err != nil {
		t.Fatalf("parse VMess URI: %v", err)
	}
	transport, ok := (*got)["transport"].(map[string]interface{})
	if !ok {
		t.Fatalf("transport has unexpected type: %#v", (*got)["transport"])
	}
	if _, exists := transport["early_data_header_name"]; exists {
		t.Fatalf("unexpected default early_data_header_name: %#v", transport["early_data_header_name"])
	}
	if _, exists := transport["max_early_data"]; exists {
		t.Fatalf("unexpected default max_early_data: %#v", transport["max_early_data"])
	}
}
