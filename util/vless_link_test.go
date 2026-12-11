package util

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/CatMsg/NovaPanel/database/model"
)

func TestLinkGeneratorSkipsNullAddresses(t *testing.T) {
	inbound := &model.Inbound{Type: "vless", Tag: "test", Options: json.RawMessage(`{}`), Addrs: json.RawMessage(`[null,{"server":"example.com","server_port":443},{"server":"","server_port":443},{"server":"example.org","server_port":0},{"server":"example.net","server_port":65536},{"server":"example.edu","server_port":1.5}]`)}
	links := LinkGenerator(json.RawMessage(`{"vless":{"uuid":"a2cdc14a-4c54-4781-9c14-3736bc1e8945"}}`), inbound, "")
	if len(links) != 1 {
		t.Fatalf("expected one valid link, got %#v", links)
	}
	if got := LinkGenerator(json.RawMessage(`{}`), nil, ""); len(got) != 0 {
		t.Fatalf("nil inbound produced links: %#v", got)
	}
}

func TestLinkGeneratorValidatesDefaultAddress(t *testing.T) {
	inbound := &model.Inbound{Type: "vless", Tag: "test", Options: json.RawMessage(`{"listen_port":443}`), Addrs: json.RawMessage(`[]`)}
	client := json.RawMessage(`{"vless":{"uuid":"a2cdc14a-4c54-4781-9c14-3736bc1e8945"}}`)
	if got := LinkGenerator(client, inbound, ""); len(got) != 0 {
		t.Fatalf("empty hostname produced links: %#v", got)
	}
	if got := LinkGenerator(client, inbound, "example.com"); len(got) != 1 {
		t.Fatalf("valid default address rejected: %#v", got)
	}
}

func TestHysteriaInvalidPortRangesDoNotPanic(t *testing.T) {
	user := map[string]interface{}{"password": "pass"}
	addrs := []map[string]interface{}{{"server": "example.com", "server_port": float64(443), "remark": "test"}}
	for _, inbound := range []map[string]interface{}{
		{"out_json": "invalid type"},
		{"out_json": json.RawMessage(`{"server_ports":[123]}`)},
	} {
		if got := hysteriaLink(user, inbound, addrs); len(got) != 0 {
			t.Fatalf("invalid Hysteria ports produced links: %#v", got)
		}
		if got := hysteria2Link(user, inbound, addrs); len(got) != 0 {
			t.Fatalf("invalid Hysteria2 ports produced links: %#v", got)
		}
	}
}

func TestShareLinksIPv6HostPort(t *testing.T) {
	inbound := map[string]interface{}{"out_json": json.RawMessage(`{}`), "method": "aes-256-gcm"}
	user := map[string]interface{}{"username": "user", "password": "pass", "uuid": "id"}
	for _, host := range []string{"2001:db8::1", "[2001:db8::1]", "example.com"} {
		addrs := []map[string]interface{}{{"server": host, "server_port": float64(8443), "remark": "test"}}
		links := map[string]string{
			"socks":       socksLink(user, addrs)[0],
			"shadowsocks": shadowsocksLink(map[string]map[string]interface{}{"shadowsocks": user}, inbound, addrs)[0],
			"hysteria":    hysteriaLink(user, inbound, addrs)[0],
			"hysteria2":   hysteria2Link(user, inbound, addrs)[0],
			"anytls":      anytlsLink(user, addrs)[0],
			"tuic":        tuicLink(user, inbound, addrs)[0],
			"trojan":      trojanLink(user, inbound, addrs)[0],
		}
		for name, link := range links {
			t.Run(name+"/"+host, func(t *testing.T) {
				parsed, err := url.Parse(link)
				want := host
				if host == "[2001:db8::1]" {
					want = "2001:db8::1"
				}
				if err != nil || parsed.Hostname() != want || parsed.Port() != "8443" {
					t.Fatalf("invalid link %q: parsed=%v err=%v", link, parsed, err)
				}
				if name != "socks" {
					out, _, err := GetOutbound(link, 0)
					if err != nil || out == nil || (*out)["server"] != want || numberAsFloat64((*out)["server_port"]) != 8443 {
						t.Fatalf("round-trip %q: outbound=%v err=%v", link, out, err)
					}
				}
			})
		}
	}
}

func TestShareLinksEscapeCredentials(t *testing.T) {
	const password = "p@ss:#% /?"
	user := map[string]interface{}{"username": "u@ser", "password": password, "uuid": "a2cdc14a-4c54-4781-9c14-3736bc1e8945"}
	addr := []map[string]interface{}{{"server": "::1", "server_port": float64(8443), "remark": "test"}}
	inbound := map[string]interface{}{"out_json": json.RawMessage(`{}`)}
	links := map[string]string{"hysteria2": hysteria2Link(user, inbound, addr)[0], "anytls": anytlsLink(user, addr)[0], "tuic": tuicLink(user, inbound, addr)[0], "trojan": trojanLink(user, inbound, addr)[0]}
	for name, link := range links {
		t.Run(name, func(t *testing.T) {
			out, _, err := GetOutbound(link, 0)
			if err != nil || out == nil || (*out)["password"] != password || (*out)["server"] != "::1" {
				t.Fatalf("round trip %q: %v, %v", link, out, err)
			}
		})
	}
	parsed, err := url.Parse(socksLink(user, addr)[0])
	if err != nil {
		t.Fatal(err)
	}
	got, _ := parsed.User.Password()
	if parsed.User.Username() != "u@ser" || got != password || parsed.Hostname() != "::1" {
		t.Fatalf("SOCKS credentials did not round-trip: %v", parsed)
	}
}

func TestNaiveAndVLESSIPv6RoundTrip(t *testing.T) {
	for _, host := range []string{"2001:db8::1", "[2001:db8::1]", "example.com"} {
		addr := []map[string]interface{}{{"server": host, "server_port": float64(8443), "remark": "test"}}
		user := map[string]interface{}{"username": "user", "password": "pass", "uuid": "id"}
		links := map[string]string{
			"naive": naiveLink(user, nil, addr)[0],
			"vless": vlessLink(user, nil, addr, false)[0],
		}
		want := host
		if host == "[2001:db8::1]" {
			want = "2001:db8::1"
		}
		for name, link := range links {
			t.Run(name+"/"+host, func(t *testing.T) {
				out, _, err := GetOutbound(link, 0)
				if err != nil || out == nil || (*out)["server"] != want || numberAsFloat64((*out)["server_port"]) != 8443 {
					t.Fatalf("round-trip %q: outbound=%v err=%v", link, out, err)
				}
			})
		}
	}
}

func TestNaiveShareLinkMatchesInboundNetworkAndQUICPreference(t *testing.T) {
	for _, tc := range []struct {
		name, options, outExtra, clientExtra, wantScheme string
	}{
		{"TCP-only", `{"network":"tcp"}`, ``, ``, "http2"},
		{"UDP-only", `{"network":"udp"}`, ``, `,"quic":false`, "http3"},
		{"dual default", `{}`, ``, ``, "http2"},
		{"dual inbound QUIC", `{}`, `"quic":true`, ``, "http3"},
		{"dual client QUIC override", `{}`, `"quic":true`, `,"quic":false`, "http2"},
		{"dual client enables QUIC", `{}`, ``, `,"quic":true`, "http3"},
		{"selected HTTP2 overrides QUIC", `{"http_version":"http2"}`, `"quic":true`, `,"quic":true`, "http2"},
		{"selected HTTP3 overrides HTTP2", `{"http_version":"http3"}`, ``, `,"quic":false`, "http3"},
		{"TCP-only ignores QUIC override", `{"network":"tcp"}`, ``, `,"quic":true`, "http2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inbound := &model.Inbound{
				Type:    "naive",
				Tag:     "naive-edge",
				Options: json.RawMessage(tc.options),
				OutJson: json.RawMessage(`{"type":"naive","tag":"naive-edge","server":"edge.example","server_port":443` + func() string {
					if tc.outExtra != "" {
						return `,` + tc.outExtra + `}`
					}
					return `}`
				}()),
				Addrs: json.RawMessage(`[{"server":"edge.example","server_port":443,"remark":"edge"}]`),
			}
			client := json.RawMessage(`{"naive":{"username":"alice","password":"secret"` + tc.clientExtra + `}}`)
			links := LinkGenerator(client, inbound, "edge.example")
			if len(links) != 1 {
				t.Fatalf("expected one link, got %#v", links)
			}
			parsed, err := url.Parse(links[0])
			if err != nil || parsed.Scheme != tc.wantScheme {
				t.Fatalf("share link = %q, parse error = %v; want scheme %q", links[0], err, tc.wantScheme)
			}
		})
	}
}

func TestNaiveHTTP3LinkRestoresQUICSetting(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte("alice:secret@edge.example:443"))
	for _, tc := range []struct {
		scheme string
		want   bool
	}{
		{"http2", false},
		{"http3", true},
		{"naive+https", false},
		{"naive+quic", true},
	} {
		t.Run(tc.scheme, func(t *testing.T) {
			outbound, _, err := GetOutbound(tc.scheme+"://"+encoded+"#edge", 0)
			if err != nil || (*outbound)["quic"] != tc.want {
				t.Fatalf("parsed outbound = %#v, err = %v; want quic=%t", outbound, err, tc.want)
			}
		})
	}
}

func TestVLESSLinkIPv6Address(t *testing.T) {
	for _, host := range []string{"2001:db8::1", "[2001:db8::1]"} {
		t.Run(host, func(t *testing.T) {
			links := vlessLink(map[string]interface{}{"uuid": "user-id"}, nil,
				[]map[string]interface{}{{"server": host, "server_port": float64(443), "remark": "test"}}, false)
			parsed, err := url.Parse(links[0])
			if err != nil || parsed.Hostname() != "2001:db8::1" || parsed.Port() != "443" {
				t.Fatalf("invalid IPv6 VLESS link %q: parsed=%v err=%v", links[0], parsed, err)
			}
		})
	}
}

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
