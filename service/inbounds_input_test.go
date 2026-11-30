package service

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
)

func TestParseClientIDs(t *testing.T) {
	ids, err := parseClientIDs("1, 2,7")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 3 || ids[0] != 1 || ids[2] != 7 {
		t.Fatalf("unexpected ids: %#v", ids)
	}
}

func TestParseClientIDsRejectsSQLAndZero(t *testing.T) {
	for _, value := range []string{"1); DELETE FROM clients;--", "0", "1,,2", "-1"} {
		if _, err := parseClientIDs(value); err == nil {
			t.Fatalf("expected %q to be rejected", value)
		}
	}
}

func TestShouldSkipInboundWithoutUsers(t *testing.T) {
	tests := []struct {
		name        string
		inboundType string
		config      string
		wantSkip    bool
	}{
		{
			name:        "naive without users",
			inboundType: "naive",
			config:      `{"type":"naive","users":[]}`,
			wantSkip:    true,
		},
		{
			name:        "naive with a user",
			inboundType: "naive",
			config:      `{"type":"naive","users":[{"username":"user","password":"secret"}]}`,
			wantSkip:    false,
		},
		{
			name:        "snell without users",
			inboundType: "snell",
			config:      `{"type":"snell","users":[]}`,
			wantSkip:    false,
		},
		{
			name:        "snell with a user",
			inboundType: "snell",
			config:      `{"type":"snell","users":[{"name":"user","userkey":"secret"}]}`,
			wantSkip:    false,
		},
		{
			name:        "other inbound without users",
			inboundType: "vless",
			config:      `{"type":"vless","users":[]}`,
			wantSkip:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := shouldSkipInboundWithoutUsers(tt.inboundType, []byte(tt.config))
			if err != nil {
				t.Fatalf("shouldSkipInboundWithoutUsers() error = %v", err)
			}
			if got != tt.wantSkip {
				t.Fatalf("shouldSkipInboundWithoutUsers() = %v, want %v", got, tt.wantSkip)
			}
		})
	}
}

func TestShouldSkipInboundWithoutUsersRejectsInvalidJSON(t *testing.T) {
	if _, err := shouldSkipInboundWithoutUsers("naive", []byte(`{"users":`)); err == nil {
		t.Fatal("expected invalid inbound JSON to fail")
	}
}

func TestApplyVLESSInboundFlow(t *testing.T) {
	tests := []struct {
		name      string
		user      string
		inbound   map[string]interface{}
		wantFlow  string
		wantField bool
	}{
		{
			name:      "selected flow overrides the client profile",
			user:      `{"name":"alice","uuid":"u","flow":"old"}`,
			inbound:   map[string]interface{}{"flow": "xtls-rprx-vision", "tls": map[string]interface{}{"enabled": true}},
			wantFlow:  "xtls-rprx-vision",
			wantField: true,
		},
		{
			name:      "explicit empty selection removes the generated client default",
			user:      `{"name":"alice","uuid":"u","flow":"xtls-rprx-vision"}`,
			inbound:   map[string]interface{}{"flow": "", "tls": map[string]interface{}{"enabled": true}},
			wantField: false,
		},
		{
			name:    "unset inbound selection ignores any old user flow",
			user:    `{"name":"alice","uuid":"u","flow":"xtls-rprx-vision"}`,
			inbound: map[string]interface{}{"tls": map[string]interface{}{"enabled": true}},
		},
		{
			name:    "legacy WS inbound drops the old user default",
			user:    `{"name":"alice","uuid":"u","flow":"xtls-rprx-vision"}`,
			inbound: map[string]interface{}{"tls": map[string]interface{}{"enabled": true}, "transport": map[string]interface{}{"type": "ws"}},
		},
		{
			name:    "gRPC inbound drops an explicitly selected Vision",
			user:    `{"name":"alice","uuid":"u"}`,
			inbound: map[string]interface{}{"flow": "xtls-rprx-vision", "tls": map[string]interface{}{"enabled": true}, "transport": map[string]interface{}{"type": "grpc"}},
		},
		{
			name:      "legacy inbound without TLS drops Vision",
			user:      `{"name":"alice","uuid":"u","flow":"xtls-rprx-vision"}`,
			inbound:   map[string]interface{}{},
			wantField: false,
		},
		{
			name:      "blank legacy user flow is omitted",
			user:      `{"name":"alice","uuid":"u","flow":""}`,
			inbound:   map[string]interface{}{"tls": map[string]interface{}{"enabled": true}},
			wantField: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := applyVLESSInboundFlow(test.user, test.inbound)
			if err != nil {
				t.Fatalf("apply VLESS flow: %v", err)
			}
			var result map[string]json.RawMessage
			if err := json.Unmarshal([]byte(got), &result); err != nil {
				t.Fatalf("decode user config: %v", err)
			}
			rawFlow, exists := result["flow"]
			if exists != test.wantField {
				t.Fatalf("flow presence = %v, want %v in %s", exists, test.wantField, got)
			}
			if exists {
				var flow string
				if err := json.Unmarshal(rawFlow, &flow); err != nil {
					t.Fatalf("decode flow: %v", err)
				}
				if flow != test.wantFlow {
					t.Fatalf("flow = %q, want %q", flow, test.wantFlow)
				}
			}
		})
	}
}

func TestFilterVLESSInboundOmitsPanelFlowAndEmptyWebSocketOptions(t *testing.T) {
	inbound := model.Inbound{Type: "vless", Tag: "vless-test"}
	config := []byte(`{"type":"vless","tag":"vless-test","flow":"xtls-rprx-vision","transport":{"type":"ws","path":"/ws","max_early_data":0,"early_data_header_name":""}}`)
	filtered, err := filterInboundCoreConfig(&inbound, config)
	if err != nil {
		t.Fatalf("filter inbound config: %v", err)
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(filtered, &result); err != nil {
		t.Fatalf("decode filtered config: %v", err)
	}
	if _, exists := result["flow"]; exists {
		t.Fatalf("panel-only flow leaked into the core inbound: %s", filtered)
	}
	var transport map[string]json.RawMessage
	if err := json.Unmarshal(result["transport"], &transport); err != nil {
		t.Fatalf("decode transport: %v", err)
	}
	for _, key := range []string{"max_early_data", "early_data_header_name"} {
		if _, exists := transport[key]; exists {
			t.Fatalf("empty %s leaked into the core config: %s", key, filtered)
		}
	}
	if _, exists := transport["path"]; !exists {
		t.Fatalf("transport path was lost: %s", filtered)
	}
}

func TestGetAllConfigSkipsNaiveInboundUntilEnabledUserIsAssigned(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "naive-inbound.db")); err != nil {
		t.Fatalf("init database: %v", err)
	}
	db := database.GetDB()
	inbound := model.Inbound{
		Type:    "naive",
		Tag:     "naive-test",
		Options: json.RawMessage(`{"listen_port":443}`),
	}
	if err := db.Create(&inbound).Error; err != nil {
		t.Fatalf("create inbound: %v", err)
	}

	linkedInboundIDs, err := json.Marshal([]uint{inbound.Id})
	if err != nil {
		t.Fatalf("marshal inbound ids: %v", err)
	}
	client := model.Client{
		Enable:   false,
		Name:     "naive-test-user",
		Config:   json.RawMessage(`{"naive":{"username":"test-user","password":"test-pass"}}`),
		Inbounds: linkedInboundIDs,
	}
	if err := db.Create(&client).Error; err != nil {
		t.Fatalf("create disabled client: %v", err)
	}

	svc := &InboundService{}
	configs, err := svc.GetAllConfig(db)
	if err != nil {
		t.Fatalf("get config without enabled users: %v", err)
	}
	if len(configs) != 0 {
		t.Fatalf("naive inbound with only a disabled user should be skipped, got %#v", configs)
	}

	if err := db.Model(&client).Update("enable", true).Error; err != nil {
		t.Fatalf("enable client: %v", err)
	}
	configs, err = svc.GetAllConfig(db)
	if err != nil {
		t.Fatalf("get config with an enabled user: %v", err)
	}
	if len(configs) != 1 {
		t.Fatalf("naive inbound with an enabled user should be included, got %#v", configs)
	}
	var config struct {
		Users []json.RawMessage `json:"users"`
	}
	if err := json.Unmarshal(configs[0], &config); err != nil {
		t.Fatalf("decode inbound config: %v", err)
	}
	if len(config.Users) != 1 {
		t.Fatalf("expected one enabled user in config, got %d", len(config.Users))
	}
}
