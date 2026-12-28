package sub

import (
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"gopkg.in/yaml.v3"
)

func TestNaiveSubscriptionMatchesInboundNetwork(t *testing.T) {
	for _, tc := range []struct {
		name, network string
		clientQuic    *bool
		wantQuic      bool
		wantQCC       bool
	}{
		{name: "UDP-only overrides client HTTP2", network: "udp", clientQuic: boolPointer(false), wantQuic: true, wantQCC: true},
		{name: "TCP-only overrides client HTTP3", network: "tcp", clientQuic: boolPointer(true), wantQuic: false},
		{name: "dual transport honors client HTTP2", clientQuic: boolPointer(false), wantQuic: false},
		{name: "dual transport honors client HTTP3", clientQuic: boolPointer(true), wantQuic: true, wantQCC: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := `{}`
			if tc.network != "" {
				options = `{"network":"` + tc.network + `"}`
			}
			client := `{"naive":{"username":"alice","password":"secret"}`
			if tc.clientQuic != nil {
				client = strings.TrimSuffix(client, `}`) + `,"quic":` + jsonBool(*tc.clientQuic) + `}`
			}
			client += `}`
			inbound := &model.Inbound{
				Type:    "naive",
				Tag:     "naive-edge",
				Options: json.RawMessage(options),
				OutJson: json.RawMessage(`{"type":"naive","tag":"naive-edge","server":"edge.example","server_port":443,"quic":true,"quic_congestion_control":"cubic"}`),
				Addrs:   json.RawMessage(`[]`),
			}
			outbounds, _, err := (&JsonService{}).getOutbounds(json.RawMessage(client), []*model.Inbound{inbound})
			if err != nil || outbounds == nil || len(*outbounds) != 1 {
				t.Fatalf("getOutbounds = %#v, %v", outbounds, err)
			}
			outbound := (*outbounds)[0]
			uot, _ := outbound["udp_over_tcp"].(map[string]interface{})
			if uot["enabled"] != true || uot["version"] != 2 {
				t.Error("expected default UoT v2")
			}
			if (outbound["quic"] == true) != tc.wantQuic {
				t.Errorf("quic = %v, want %t", outbound["quic"], tc.wantQuic)
			}
			_, hasQCC := outbound["quic_congestion_control"]
			if hasQCC != tc.wantQCC {
				t.Errorf("quic_congestion_control present = %t, want %t", hasQCC, tc.wantQCC)
			}
		})
	}
}

func TestCustomMihomoNaiveSubscription(t *testing.T) {
	for _, tc := range []struct {
		name, network, udp string
		quic               bool
		wantVersion        int
	}{
		{"HTTP2", "tcp", `false`, false, 0},
		{"HTTP2 default version", "tcp", `true`, false, 2},
		{"HTTP3 disabled", "udp", `{"enabled":false}`, true, 0},
		{"HTTP3 with UOT", "udp", `{"enabled":true,"version":2}`, true, 2},
		{"HTTP2 legacy UoT", "tcp", `{"enabled":true,"version":1}`, false, 1},
		{"HTTP3 legacy UoT", "udp", `{"enabled":true,"version":1}`, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inbound := &model.Inbound{
				Type: "naive", Tag: "naive-edge", Options: json.RawMessage(`{"network":"` + tc.network + `"}`),
				OutJson: json.RawMessage(`{"type":"naive","tag":"naive-edge","server":"edge.example","server_port":443,"tls":{"enabled":true,"server_name":"sni.example","utls":{"enabled":true,"fingerprint":"safari"}},"udp_over_tcp":` + tc.udp + `}`),
				Addrs:   json.RawMessage(`[]`),
			}
			client := json.RawMessage(`{"naive":{"username":"alice","password":"test-password"}}`)
			outbounds, _, err := (&JsonService{}).getOutbounds(client, []*model.Inbound{inbound}, "clash")
			if err != nil {
				t.Fatal(err)
			}
			profile, err := (&ClashService{}).ConvertToClashMeta(outbounds, basicClashConfig)
			if err != nil {
				t.Fatal(err)
			}
			var config struct {
				Proxies []map[string]interface{} `yaml:"proxies"`
				Groups  []map[string]interface{} `yaml:"proxy-groups"`
			}
			if err := yaml.Unmarshal([]byte(profile), &config); err != nil || len(config.Proxies) != 1 {
				t.Fatalf("parse generated profile: %v", err)
			}
			node := config.Proxies[0]
			for key, want := range map[string]interface{}{"name": "naive-edge", "type": "naive", "server": "edge.example", "port": 443, "username": "alice", "password": "test-password", "sni": "sni.example", "protocol": map[bool]string{true: "quic", false: "https"}[tc.quic], "udp": tc.wantVersion != 0, "udp-over-tcp": tc.wantVersion != 0} {
				if node[key] != want {
					t.Errorf("field %s = %v, want %v", key, node[key], want)
				}
			}
			for _, key := range []string{"quic", "udp_over_tcp", "quic_congestion_control"} {
				if _, ok := node[key]; ok {
					t.Errorf("unexpected sing-box field %s", key)
				}
			}
			if v, present := node["udp-over-tcp-version"]; present != (tc.wantVersion != 0) || (present && v != tc.wantVersion) {
				t.Errorf("udp-over-tcp-version = %v, expected version %d (0 means omitted)", v, tc.wantVersion)
			}
			if _, ok := node["client-fingerprint"]; ok {
				t.Error("Naive must not export a uTLS fingerprint")
			}
			if !strings.Contains(profile, "naive-edge") || len(config.Groups) < 2 {
				t.Fatal("Naive node or proxy groups missing")
			}
		})
	}
}

func TestCustomMihomoNaiveRejectsUnrepresentableSecurity(t *testing.T) {
	for _, tls := range []map[string]interface{}{
		{"enabled": false},
		{"enabled": true, "insecure": true},
		{"enabled": true, "certificate": []interface{}{"certificate"}},
		{"enabled": true, "certificate_path": "/server/ca.pem"},
	} {
		outbounds := []map[string]interface{}{{"type": "naive", "tag": "edge", "server": "example.com", "server_port": 443, "tls": tls}}
		if _, err := (&ClashService{}).ConvertToClashMeta(&outbounds, basicClashConfig); err == nil {
			t.Errorf("expected unsupported TLS configuration to fail: %#v", tls)
		}
	}
}

func TestCustomMihomoNaiveInUserClashSubscription(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "naive-subscription.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	if sqlDB, err := db.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	inbound := model.Inbound{
		Type: "naive", Tag: "kr-naive", Options: json.RawMessage(`{"network":"udp"}`), Addrs: json.RawMessage(`[]`),
		OutJson: json.RawMessage(`{"type":"naive","tag":"kr-naive","server":"edge.example","server_port":8855,"quic":true,"tls":{"enabled":true,"server_name":"edge.example","utls":{"enabled":true,"fingerprint":"safari"}}}`),
	}
	if err := db.Create(&inbound).Error; err != nil {
		t.Fatal(err)
	}
	ids, err := json.Marshal([]uint{inbound.Id})
	if err != nil {
		t.Fatal(err)
	}
	client := model.Client{Enable: true, Name: "naive-user", Config: json.RawMessage(`{"naive":{"username":"alice","password":"secret"}}`), Inbounds: ids}
	if err := db.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	profile, _, err := (&ClashService{}).GetClash(client.Name, "panel.example")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Proxies []map[string]interface{} `yaml:"proxies"`
		Groups  []struct {
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal([]byte(*profile), &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Proxies) != 1 || config.Proxies[0]["type"] != "naive" || config.Proxies[0]["protocol"] != "quic" {
		t.Fatalf("expected HTTP/3 Naive proxy, got %#v", config.Proxies)
	}
	for _, group := range config.Groups {
		found := false
		for _, tag := range group.Proxies {
			if strings.HasPrefix(tag, "kr-naive") {
				found = true
			}
		}
		if !found {
			t.Fatalf("Naive proxy missing from group: %#v", group.Proxies)
		}
	}
}

func TestNaiveSingleClashNodeUsesSelectedVersion(t *testing.T) {
	for _, tc := range []struct {
		version string
		quic    bool
	}{
		{"http2", false},
		{"http3", true},
	} {
		t.Run(tc.version, func(t *testing.T) {
			inbound := &model.Inbound{
				Type: "naive", Tag: "kr-naive", Options: json.RawMessage(`{"http_version":"` + tc.version + `"}`),
				OutJson: json.RawMessage(`{"type":"naive","tag":"kr-naive","server":"edge.example","server_port":8855,"quic":true,"tls":{"enabled":true,"server_name":"edge.example"}}`),
				Addrs:   json.RawMessage(`[]`),
			}
			client := json.RawMessage(`{"naive":{"username":"alice","password":"secret","quic":false}}`)
			outbounds, _, err := (&JsonService{}).getOutbounds(client, []*model.Inbound{inbound}, "clash")
			if err != nil {
				t.Fatal(err)
			}
			profile, err := (&ClashService{}).ConvertToClashMeta(outbounds, basicClashConfig)
			if err != nil {
				t.Fatal(err)
			}
			var config struct {
				Proxies []map[string]interface{} `yaml:"proxies"`
			}
			if err := yaml.Unmarshal([]byte(profile), &config); err != nil || len(config.Proxies) != 1 {
				t.Fatalf("expected exactly one Naive node: %#v, %v", config.Proxies, err)
			}
			node := config.Proxies[0]
			if node["protocol"] != map[bool]string{true: "quic", false: "https"}[tc.quic] || node["udp"] != true || node["udp-over-tcp"] != true || node["udp-over-tcp-version"] != 2 {
				t.Error("unexpected transport or missing default UoT v2")
			}
		})
	}
}

func TestManagedNaiveLinksFollowCurrentSettings(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "naive-links.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	if sqlDB, err := db.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	inbound := model.Inbound{Type: "naive", Tag: "edge", Options: json.RawMessage(`{"network":"udp"}`), OutJson: json.RawMessage(`{"quic":false}`)}
	if err := db.Create(&inbound).Error; err != nil {
		t.Fatal(err)
	}
	ids, _ := json.Marshal([]uint{inbound.Id})
	old := "http2://" + base64.StdEncoding.EncodeToString([]byte("alice:secret@edge.example:443")) + "#edge"
	links, _ := json.Marshal([]Link{{Type: "local", Remark: "edge", Uri: old}, {Type: "external", Remark: "edge", Uri: old}})
	client := model.Client{Inbounds: ids, Links: links, Config: json.RawMessage(`{"naive":{"quic":false}}`)}
	if err := filterExcludedInboundLinks(&client); err != nil {
		t.Fatal(err)
	}
	var result []Link
	if err := json.Unmarshal(client.Links, &result); err != nil || len(result) != 2 {
		t.Fatalf("links = %#v, err = %v", result, err)
	}
	if !strings.HasPrefix(result[0].Uri, "http3://") || result[1].Uri != old {
		t.Fatalf("managed link not synchronized or external link modified: %#v", result)
	}
}

func boolPointer(value bool) *bool { return &value }

func jsonBool(value bool) string {
	if value {
		return "true"
	}
	return "false"
}
