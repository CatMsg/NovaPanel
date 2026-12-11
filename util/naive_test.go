package util

import (
	"encoding/json"
	"testing"

	"github.com/CatMsg/NovaPanel/database/model"
)

func TestFillOutJsonSetsNaiveQUICFromInboundNetwork(t *testing.T) {
	for _, tc := range []struct {
		name, options string
		wantQuic      bool
		wantQCC       bool
	}{
		{name: "UDP-only enables HTTP3", options: `{"network":"udp","listen_port":8443}`, wantQuic: true},
		{name: "UDP-only array enables HTTP3", options: `{"network":["udp"],"listen_port":8443}`, wantQuic: true},
		{name: "TCP-only disables HTTP3", options: `{"network":"tcp","listen_port":8443,"quic_congestion_control":"cubic"}`},
		{name: "HTTP3 hint for dual network", options: `{"http_version":"http3","listen_port":8443}`, wantQuic: true},
		{name: "dual network enables HTTP3 when congestion is selected", options: `{"listen_port":8443,"quic_congestion_control":"cubic"}`, wantQuic: true, wantQCC: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inbound := &model.Inbound{Type: "naive", Tag: "naive-edge", Options: json.RawMessage(tc.options), OutJson: json.RawMessage(`{}`), Addrs: json.RawMessage(`[]`)}
			if err := FillOutJson(inbound, "edge.example"); err != nil {
				t.Fatalf("FillOutJson: %v", err)
			}
			var outbound map[string]interface{}
			if err := json.Unmarshal(inbound.OutJson, &outbound); err != nil {
				t.Fatal(err)
			}
			if (outbound["quic"] == true) != tc.wantQuic {
				t.Errorf("outbound quic = %v, want %t", outbound["quic"], tc.wantQuic)
			}
			_, hasQCC := outbound["quic_congestion_control"]
			if hasQCC != tc.wantQCC {
				t.Errorf("outbound congestion control present = %t, want %t", hasQCC, tc.wantQCC)
			}
		})
	}
}
