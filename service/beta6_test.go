package service

import (
	"encoding/json"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"path/filepath"
	"testing"
)

func TestBeta6RetiredServices(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "services.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
	db := database.GetDB()
	svc := ServicesService{}
	for _, kind := range []string{"ccm", "ocm"} {
		if err := db.Create(&model.Service{Tag: kind, Type: kind, Options: json.RawMessage(`{}`)}).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Save(db, "new", json.RawMessage(`{"type":"`+kind+`","tag":"test"}`)); err == nil {
			t.Fatal("accepted retired service")
		}
	}
	if v, err := svc.GetAllConfig(db); err != nil || len(v) != 0 {
		t.Fatalf("retired service reached runtime: %v %v", v, err)
	}
	if v, err := svc.GetAll(); err != nil || len(*v) != 2 {
		t.Fatalf("lost archived records: %v", err)
	}
	if action, err := svc.Save(db, "del", json.RawMessage(`"ccm"`)); err != nil || action != nil {
		t.Fatalf("delete: %v", err)
	}
}
func TestBeta6Migrations(t *testing.T) {
	raw := []byte(`{"endpoints":[{"type":"masque-client","capsule_include_context_id":false}],"outbounds":[{"type":"naive","quic_session_receive_window":"4 MB"}],"inbounds":[{"type":"tailcat","derp_servers":[{"host":"relay.example","derp_port":443,"cert_name":"edge.example"}]}]}`)
	var config map[string]any
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateBeta6(config); err != nil {
			t.Fatal(err)
		}
	}
	if objectList(config["endpoints"])[0]["disable_capsule_context_id"] != true || objectList(config["outbounds"])[0]["connection_receive_window"] != "4 MB" {
		t.Fatal(config)
	}
	srv := objectList(objectList(config["inbounds"])[0]["derp_servers"])[0]
	if srv["server"] != "relay.example" || srv["tls"].(map[string]any)["server_name"] != "edge.example" {
		t.Fatal(srv)
	}
	if err := migrateBeta6(map[string]any{"endpoints": []any{map[string]any{"type": "masque-client", "disable_capsule_context_id": true, "capsule_include_context_id": true}}}); err == nil {
		t.Fatal("accepted conflicting migration")
	}
}
func TestBeta6ReferenceGraph(t *testing.T) {
	ref := map[string]any{"tag": "edge", "peer": "a"}
	tags := outboundDependencies(map[string]any{"outbounds": []any{ref, "direct", ref}})
	if len(tags) != 2 || !containsString(tags, "edge") {
		t.Fatal(tags)
	}
	var refs []configReference
	collectRuleReferences(map[string]any{"outbound": ref}, "route", &refs)
	if len(refs) != 1 || refs[0].tag != "edge" {
		t.Fatal(refs)
	}
}

func TestBeta6DialerReferences(t *testing.T) {
	for _, raw := range []string{
		`{"endpoints":[{"type":"tailscale","tag":"ts","derp_dialer":{"detour":"missing"}}]}`,
		`{"endpoints":[{"type":"tailscale","tag":"ts","wireguard_dialer":{"detour":"group"}}],"outbounds":[{"type":"selector","tag":"group","outbounds":[{"tag":"ts","exit_node":"east"}]}]}`,
		`{"http_clients":[{"tag":"h","detour":{"tag":"missing","peer":"east"}}]}`,
	} {
		if err := validateConfigReferences([]byte(raw)); err == nil {
			t.Errorf("accepted missing or cyclic reference: %s", raw)
		}
	}
}

func TestBeta6SingleDERPAndNullNaiveWindow(t *testing.T) {
	var cfg map[string]any
	if err := json.Unmarshal([]byte(`{"inbounds":[{"type":"tailcat","derp_servers":{"host":"example.org","derp_port":443}}],"outbounds":[{"type":"naive","quic_session_receive_window":null}]}`), &cfg); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateBeta6(cfg); err != nil {
			t.Fatal(err)
		}
		srv := objectList(cfg["inbounds"])[0]["derp_servers"].(map[string]any)
		if srv["server"] != "example.org" || srv["server_port"] != float64(443) {
			t.Fatal(srv)
		}
		if _, ok := objectList(cfg["outbounds"])[0]["quic_session_receive_window"]; ok {
			t.Fatal("retained obsolete null field")
		}
	}
}
