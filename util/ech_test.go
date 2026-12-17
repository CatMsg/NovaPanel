package util

import (
	"encoding/json"
	"testing"

	"github.com/CatMsg/NovaPanel/database/model"
)

func TestFillOutJsonECHClientState(t *testing.T) {
	for _, tc := range []struct {
		name, server, client string
		wantEnabled          bool
	}{
		{"enabled without client object", `{"enabled":true,"ech":{"enabled":true}}`, `{}`, true},
		{"empty ECH object", `{"enabled":true,"ech":{}}`, `{}`, false},
		{"client-only edge ECH", `{"enabled":true}`, `{"ech":{"enabled":true,"query_server_name":"edge.example"}}`, true},
		{"null client", `{"enabled":true,"ech":{"enabled":true}}`, `null`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inbound := &model.Inbound{Type: "vless", Tag: "test", TlsId: 1,
				Tls:     &model.Tls{Server: json.RawMessage(tc.server), Client: json.RawMessage(tc.client)},
				Options: json.RawMessage(`{"listen_port":443}`), OutJson: json.RawMessage(`{}`)}
			if err := FillOutJson(inbound, "edge.example"); err != nil {
				t.Fatal(err)
			}
			var result map[string]interface{}
			if err := json.Unmarshal(inbound.OutJson, &result); err != nil {
				t.Fatal(err)
			}
			tls := result["tls"].(map[string]interface{})
			ech, _ := tls["ech"].(map[string]interface{})
			if (ech["enabled"] == true) != tc.wantEnabled {
				t.Fatalf("unexpected ECH: %#v", ech)
			}
			if tc.name == "client-only edge ECH" && ech["query_server_name"] != "edge.example" {
				t.Fatalf("lost DNS query name: %#v", ech)
			}
		})
	}
}
