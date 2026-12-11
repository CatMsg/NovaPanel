package sub

import (
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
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

func TestMihomoSubscriptionOmitsNaiveOutbound(t *testing.T) {
	outbounds := []map[string]interface{}{
		{"type": "naive", "tag": "naive-edge", "server": "edge.example", "server_port": 443, "quic": true},
		{"type": "socks", "tag": "socks-edge", "server": "edge.example", "server_port": 1080},
	}
	profile, err := (&ClashService{}).ConvertToClashMeta(&outbounds, basicClashConfig)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(profile, "naive-edge") || strings.Contains(profile, "type: naive") {
		t.Fatalf("unsupported Naive outbound leaked into Mihomo profile: %s", profile)
	}
	if !strings.Contains(profile, "socks-edge") {
		t.Fatalf("supported proxy missing from Mihomo profile: %s", profile)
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
