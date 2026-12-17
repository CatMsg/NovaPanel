package database

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func restoreReviewSnapshot(t *testing.T, fleet string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot.db")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	createCompleteTestSchema(t, conn)
	if err := conn.Create(restoreReviewSettings(fleet)).Error; err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRestoreValidationRejectsUnrelatedForeignKeyOrphans(t *testing.T) {
	path := restoreReviewSnapshot(t, "[]")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	for _, statement := range []string{
		"PRAGMA foreign_keys=OFF",
		"CREATE TABLE restore_parent (id INTEGER PRIMARY KEY)",
		"CREATE TABLE restore_child (parent_id INTEGER REFERENCES restore_parent(id))",
		"INSERT INTO restore_child(parent_id) VALUES (404)",
	} {
		if err := conn.Exec(statement).Error; err != nil {
			_ = sqlDB.Close()
			t.Fatalf("prepare restore orphan: %v", err)
		}
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := validateAndSanitizeRestoreDB(path); err == nil || !strings.Contains(err.Error(), "foreign key violation") {
		t.Fatalf("restore should reject unrelated foreign key orphan before replacement, got %v", err)
	}
}

func restoreReviewSettings(fleet string) []model.Setting {
	values := map[string]string{
		"maintenanceMode": "false",
		"sessionMaxAge":   "0",
		"subUpdates":      "0",
		"secret":          "restore-test-signing-secret-32-bytes",
		"timeLocation":    "UTC",
		"webPort":         "2095",
		"subPort":         "2096",
		"webPath":         "/app/",
		"subPath":         "/sub/",
		"config":          `{"log":{"level":"info"}}`,
		"fleetServers":    fleet,
	}
	settings := make([]model.Setting, 0, len(CurrentRequiredSettingKeys())+1)
	for _, key := range CurrentRequiredSettingKeys() {
		settings = append(settings, model.Setting{Key: key, Value: values[key]})
	}
	settings = append(settings, model.Setting{Key: "fleetServers", Value: fleet})
	return settings
}

func TestReadRestoreTLSFileRejectsFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restore-cert.fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("create FIFO fixture: %v", err)
	}

	result := make(chan error, 1)
	go func() {
		_, err := readRestoreTLSFile(path)
		result <- err
	}()

	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "unsupported type") {
			t.Fatalf("FIFO should be rejected as unsupported TLS material, got %v", err)
		}
	case <-time.After(2 * time.Second):
		// Release a blocking open so a failed regression does not leak a goroutine.
		writer, openErr := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if openErr == nil {
			_ = writer.Close()
		}
		t.Fatal("opening a FIFO TLS path blocked instead of rejecting the special file")
	}
}

func TestRestoreReviewFleetValidationParity(t *testing.T) {
	var tooManyFleet strings.Builder
	tooManyFleet.WriteByte('[')
	for index := 0; index <= MaxFleetServers; index++ {
		if index > 0 {
			tooManyFleet.WriteByte(',')
		}
		tooManyFleet.WriteString(`{}`)
	}
	tooManyFleet.WriteByte(']')
	tooLargeFleet := strings.Repeat(" ", MaxFleetConfigBytes+1)
	for _, test := range []struct {
		name, value string
		valid       bool
	}{
		{"empty", "", true}, {"whitespace", "  ", true},
		{"array", "[]", true}, {"objects", `[{"id":"test-only"}]`, true},
		{"too many servers", tooManyFleet.String(), false}, {"too many bytes", tooLargeFleet, false},
		{"malformed", "synthetic-private-invalid-fleet", false},
		{"null", "null", false}, {"object", "{}", false},
		{"scalar", "1", false}, {"non_object_array", `["synthetic-private"]`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := restoreReviewSnapshot(t, test.value)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			counts, rehearsalErr := RehearseDB(context.Background(), path)
			if (rehearsalErr == nil) != test.valid {
				t.Errorf("rehearsal acceptance differs from restore rules: accepted=%t", rehearsalErr == nil)
			}
			if rehearsalErr != nil && strings.Contains(rehearsalErr.Error(), "synthetic-private") {
				t.Error("validation error exposed private setting content")
			}
			if test.valid && counts["users"] != 0 {
				t.Error("rehearsal initialized a missing default user")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("rehearsal modified snapshot bytes")
			}
			if restoreErr := validateAndSanitizeRestoreDB(path); (restoreErr == nil) != test.valid {
				t.Errorf("actual restore acceptance differs from rehearsal: accepted=%t", restoreErr == nil)
			}
		})
	}
}

func TestRestoreRejectsMissingCurrentSettingsWithoutBackfill(t *testing.T) {
	path := restoreReviewSnapshot(t, "[]")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Where("key = ?", "remoteBackupState").Delete(&model.Setting{}).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := conn.DB()
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := RehearseDB(context.Background(), path); err == nil || !strings.Contains(err.Error(), "settings are incomplete") {
		t.Fatalf("missing required setting should be rejected during rehearsal, got %v", err)
	}
	if err := validateAndSanitizeRestoreDB(path); err == nil {
		t.Fatal("restore accepted a snapshot missing a required current setting")
	}
	check, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := check.Model(&model.Setting{}).Where("key = ?", "remoteBackupState").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	checkSQL, _ := check.DB()
	_ = checkSQL.Close()
	if count != 0 {
		t.Fatal("restore validation silently recreated a missing setting")
	}
}

func TestRestoreRejectsIncompleteOrInvalidStartupSettings(t *testing.T) {
	for _, test := range []struct {
		name  string
		key   string
		value *string
	}{
		{name: "missing session setting", key: "sessionMaxAge"},
		{name: "empty session duration", key: "sessionMaxAge", value: stringPointer("")},
		{name: "overflow session duration", key: "sessionMaxAge", value: stringPointer("9223372036854775807")},
		{name: "invalid subscription interval", key: "subUpdates", value: stringPointer("never")},
		{name: "invalid maintenance mode", key: "maintenanceMode", value: stringPointer("maybe")},
		{name: "empty timezone", key: "timeLocation", value: stringPointer("")},
		{name: "padded timezone", key: "timeLocation", value: stringPointer(" UTC ")},
		{name: "invalid timezone", key: "timeLocation", value: stringPointer("Not/A_Real_Zone")},
		{name: "empty signing secret", key: "secret", value: stringPointer("")},
		{name: "malformed sing-box config", key: "config", value: stringPointer("not-json")},
		{name: "non-object sing-box config", key: "config", value: stringPointer("[]")},
		{name: "out-of-range panel port", key: "webPort", value: stringPointer("0")},
		{name: "duplicate panel ports", key: "subPort", value: stringPointer("2095")},
		{name: "unsafe web path", key: "webPath", value: stringPointer("/panel/*route/")},
		{name: "unsafe subscription path", key: "subPath", value: stringPointer("/sub/../private/")},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := restoreReviewSnapshot(t, "[]")
			conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if test.value == nil {
				if err := conn.Where("key = ?", test.key).Delete(&model.Setting{}).Error; err != nil {
					t.Fatal(err)
				}
			} else if err := conn.Model(&model.Setting{}).Where("key = ?", test.key).Update("value", *test.value).Error; err != nil {
				t.Fatal(err)
			}
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			if err := sqlDB.Close(); err != nil {
				t.Fatal(err)
			}

			if _, err := RehearseDB(context.Background(), path); err == nil {
				t.Fatal("rehearsal accepted invalid startup settings")
			}
			if err := validateAndSanitizeRestoreDB(path); err == nil {
				t.Fatal("restore accepted invalid startup settings")
			}
		})
	}
}

func TestRestoreRejectsInvalidPersistedJSON(t *testing.T) {
	for _, test := range []struct {
		name   string
		seed   func(*gorm.DB) error
		table  string
		column string
		value  string
	}{
		{
			name: "inbound options must be an object", table: "inbounds", column: "options", value: `[]`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Inbound{Type: "socks", Tag: "restore-json-inbound", Options: json.RawMessage(`{}`)}).Error
			},
		},
		{
			name: "inbound addresses must be an array", table: "inbounds", column: "addrs", value: `{}`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Inbound{Type: "socks", Tag: "restore-json-addrs", Addrs: json.RawMessage(`[]`), Options: json.RawMessage(`{}`)}).Error
			},
		},
		{
			name: "inbound addresses must contain objects", table: "inbounds", column: "addrs", value: `[7]`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Inbound{Type: "socks", Tag: "restore-json-addrs-item", Addrs: json.RawMessage(`[]`), Options: json.RawMessage(`{}`)}).Error
			},
		},
		{
			name: "outbound options syntax", table: "outbounds", column: "options", value: `{broken`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Outbound{Type: "direct", Tag: "restore-json-outbound", Options: json.RawMessage(`{}`)}).Error
			},
		},
		{
			name: "TLS server syntax", table: "tls", column: "server", value: `{broken`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Tls{Name: "restore-json-tls", Server: json.RawMessage(`{}`), Client: json.RawMessage(`{}`)}).Error
			},
		},
		{
			name: "service options syntax", table: "services", column: "options", value: `{broken`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Service{Type: "v2ray", Tag: "restore-json-service", Options: json.RawMessage(`{}`)}).Error
			},
		},
		{
			name: "endpoint extensions must be an object", table: "endpoints", column: "ext", value: `[]`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Endpoint{Type: "wireguard", Tag: "restore-json-endpoint", Options: json.RawMessage(`{}`), Ext: json.RawMessage(`{}`)}).Error
			},
		},
		{
			name: "client config must be an object", table: "clients", column: "config", value: `[]`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Client{Name: "restore-json-client", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), History: json.RawMessage(`[]`)}).Error
			},
		},
		{
			name: "client protocol configs must be objects", table: "clients", column: "config", value: `{"vless":[]}`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Client{Name: "restore-json-client-protocol", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), History: json.RawMessage(`[]`)}).Error
			},
		},
		{
			name: "client inbound bindings must be an array", table: "clients", column: "inbounds", value: `{}`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Client{Name: "restore-json-client-inbounds", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), History: json.RawMessage(`[]`)}).Error
			},
		},
		{
			name: "client inbound IDs must be unsigned integers", table: "clients", column: "inbounds", value: `[{"id":1}]`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Client{Name: "restore-json-client-inbound-id", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), History: json.RawMessage(`[]`)}).Error
			},
		},
		{
			name: "client subscription links must be objects", table: "clients", column: "links", value: `[7]`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Client{Name: "restore-json-client-links", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), History: json.RawMessage(`[]`)}).Error
			},
		},
		{
			name: "client history syntax", table: "clients", column: "history", value: `{broken`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Client{Name: "restore-json-client-history", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), History: json.RawMessage(`[]`)}).Error
			},
		},
		{
			name: "client history entries must be objects", table: "clients", column: "history", value: `[7]`,
			seed: func(conn *gorm.DB) error {
				return conn.Create(&model.Client{Name: "restore-json-client-history-item", Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`), History: json.RawMessage(`[]`)}).Error
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := restoreReviewSnapshot(t, "[]")
			conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if err := test.seed(conn); err != nil {
				t.Fatal(err)
			}
			if err := conn.Exec("UPDATE "+test.table+" SET "+test.column+" = ?", test.value).Error; err != nil {
				t.Fatal(err)
			}
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			if err := sqlDB.Close(); err != nil {
				t.Fatal(err)
			}

			if _, err := RehearseDB(context.Background(), path); err == nil {
				t.Fatal("rehearsal accepted malformed persisted JSON")
			}
			if err := validateAndSanitizeRestoreDB(path); err == nil {
				t.Fatal("restore accepted malformed persisted JSON")
			}
		})
	}
}

func TestRestoreRejectsMalformedJSONSettings(t *testing.T) {
	for _, test := range []struct {
		key   string
		value string
	}{
		{key: "remoteBackupConfig", value: `{broken`},
		{key: "remoteBackupConfig", value: `{"intervalMinutes":"bad"}`},
		{key: "remoteBackupState", value: `[]`},
		{key: "remoteBackupState", value: `{"lastStartedAt":"not-a-date"}`},
		{key: "outboundFailover", value: `{}`},
		{key: "outboundFailover", value: `[3]`},
		{key: "subJsonExt", value: `{broken`},
	} {
		t.Run(test.key, func(t *testing.T) {
			path := restoreReviewSnapshot(t, "[]")
			conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.Model(&model.Setting{}).Where("key = ?", test.key).Update("value", test.value).Error; err != nil {
				t.Fatal(err)
			}
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			if err := sqlDB.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := RehearseDB(context.Background(), path); err == nil {
				t.Fatal("rehearsal accepted malformed JSON setting")
			}
		})
	}
}

func TestRestorePreflightBoundsSettingsBeforeLoadingValues(t *testing.T) {
	path := restoreReviewSnapshot(t, "[]")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	value := strings.Repeat("x", int(MaxRestoreSettingValueBytes+1))
	if err := conn.Create(&model.Setting{Key: "futureExtensionSetting", Value: value}).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := RehearseDB(context.Background(), path); err == nil || !strings.Contains(err.Error(), "setting exceeds") {
		t.Fatalf("rehearsal should reject an oversized setting before loading it, got %v", err)
	}
}

func TestRestorePreflightBoundsJSONColumnsBeforeLoadingValues(t *testing.T) {
	path := restoreReviewSnapshot(t, "[]")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	value := json.RawMessage(`{"payload":"` + strings.Repeat("x", int(MaxRestoreJSONColumnBytes+1)) + `"}`)
	if err := conn.Create(&model.Changes{Actor: "restore-test", Key: "payload", Action: "test", Obj: value}).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := RehearseDB(context.Background(), path); err == nil || !strings.Contains(err.Error(), "changes.obj exceeds") {
		t.Fatalf("rehearsal should reject an oversized JSON column before loading it, got %v", err)
	}
}

func TestRestoreAcceptsExpectedPersistedJSONShapes(t *testing.T) {
	path := restoreReviewSnapshot(t, "[]")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rows := []any{
		&model.Tls{Name: "restore-valid-tls", Server: json.RawMessage(`{"enabled":true}`), Client: json.RawMessage(`{"enabled":true}`)},
		&model.Inbound{Type: "vless", Tag: "restore-valid-inbound", Addrs: json.RawMessage(`[{"server":"edge.example","server_port":443}]`), OutJson: json.RawMessage(`{"type":"direct"}`), Options: json.RawMessage(`{"listen_port":443}`)},
		&model.Outbound{Type: "direct", Tag: "restore-valid-outbound", Options: json.RawMessage(`{"domain_strategy":"ipv4_only"}`)},
		&model.Service{Type: "v2ray", Tag: "restore-valid-service", Options: json.RawMessage(`{"listen_port":10000}`)},
		&model.Endpoint{Type: "wireguard", Tag: "restore-valid-endpoint", Options: json.RawMessage(`{"listen_port":20000}`), Ext: json.RawMessage(`{"reserved":[1,2,3]}`)},
		&model.Client{
			Name:     "restore-valid-client",
			Config:   json.RawMessage(`{"vless":{"uuid":"00000000-0000-4000-8000-000000000001"}}`),
			Inbounds: json.RawMessage(`[1,2]`),
			Links:    json.RawMessage(`[{"type":"local","remark":"restore-valid-inbound","uri":"vless://example"}]`),
			History:  json.RawMessage(`[{"dateTime":1,"domain":"example.com","futureField":{"retained":true}}]`),
		},
		&model.Changes{Actor: "admin", Key: "inbound", Action: "update", Obj: json.RawMessage(`{"tag":"restore-valid-inbound"}`)},
	}
	for _, row := range rows {
		if err := conn.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{
		"remoteBackupConfig": `{"enabled":false,"intervalMinutes":1440,"retention":7}`,
		"remoteBackupState":  `{"lastStartedAt":"2026-12-01T00:00:00Z"}`,
		"outboundFailover":   `[{"tag":"failover","members":["one","two"],"enabled":true}]`,
		"subJsonExt":         `{"route":{"rules":[]}}`,
	} {
		if err := conn.Model(&model.Setting{}).Where("key = ?", key).Update("value", value).Error; err != nil {
			t.Fatal(err)
		}
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := RehearseDB(context.Background(), path); err != nil {
		t.Fatalf("valid persisted JSON was rejected: %v", err)
	}
}

func stringPointer(value string) *string {
	return &value
}

func TestRestoreReviewRehearsalDoesNotSanitizeTLS(t *testing.T) {
	path := restoreReviewSnapshot(t, "[]")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing.pem")
	for key, value := range map[string]string{"webCertFile": missing, "webKeyFile": missing, "webDomain": "test.invalid"} {
		if err := conn.Model(&model.Setting{}).Where("key = ?", key).Update("value", value).Error; err != nil {
			_ = sqlDB.Close()
			t.Fatal(err)
		}
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RehearseDB(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("rehearsal sanitized machine-specific settings")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("rehearsal created a database sidecar")
		}
	}
	if err := validateAndSanitizeRestoreDB(path); err != nil {
		t.Fatal(err)
	}
	afterRestore, err := os.ReadFile(path)
	if err != nil || bytes.Equal(before, afterRestore) {
		t.Fatal("actual restore did not perform its TLS sanitization")
	}
}

func TestRestoreSanitizesInvalidTLSKeyPairsAndDomains(t *testing.T) {
	certA, keyA := writeRestoreReviewTLSFiles(t)
	keyB := writeRestoreReviewMismatchedKey(t)
	invalidCert := filepath.Join(t.TempDir(), "invalid.pem")
	if err := os.WriteFile(invalidCert, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, prefix := range []string{"web", "sub"} {
		for _, test := range []struct {
			name, cert, key, domain string
			valid                   bool
		}{
			{name: "invalid_pem", cert: invalidCert, key: keyA, domain: "example.com"},
			{name: "mismatched_key", cert: certA, key: keyB, domain: "example.com"},
			{name: "domain_mismatch", cert: certA, key: keyA, domain: "example.invalid"},
			{name: "valid", cert: certA, key: keyA, domain: "example.com", valid: true},
		} {
			t.Run(prefix+"/"+test.name, func(t *testing.T) {
				path := restoreReviewSnapshot(t, "[]")
				conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
				if err != nil {
					t.Fatal(err)
				}
				sqlDB, err := conn.DB()
				if err != nil {
					t.Fatal(err)
				}
				for key, value := range map[string]string{
					prefix + "CertFile": test.cert,
					prefix + "KeyFile":  test.key,
					prefix + "Domain":   test.domain,
				} {
					if err := conn.Model(&model.Setting{}).Where("key = ?", key).Update("value", value).Error; err != nil {
						_ = sqlDB.Close()
						t.Fatal(err)
					}
				}
				if err := sqlDB.Close(); err != nil {
					t.Fatal(err)
				}

				if err := validateAndSanitizeRestoreDB(path); err != nil {
					t.Fatalf("validate restore DB: %v", err)
				}
				check, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
				if err != nil {
					t.Fatal(err)
				}
				var settings []model.Setting
				if err := check.Where("key IN ?", []string{prefix + "CertFile", prefix + "KeyFile", prefix + "Domain"}).Find(&settings).Error; err != nil {
					t.Fatal(err)
				}
				checkSQL, err := check.DB()
				if err != nil {
					t.Fatal(err)
				}
				if err := checkSQL.Close(); err != nil {
					t.Fatal(err)
				}
				got := make(map[string]string, len(settings))
				for _, setting := range settings {
					got[setting.Key] = setting.Value
				}
				if test.valid {
					if got[prefix+"CertFile"] != test.cert || got[prefix+"KeyFile"] != test.key || got[prefix+"Domain"] != test.domain {
						t.Fatalf("valid TLS configuration was not preserved: %#v", got)
					}
				} else {
					for _, suffix := range []string{"CertFile", "KeyFile", "Domain"} {
						if got[prefix+suffix] != "" {
							t.Fatalf("invalid TLS setting %s was not cleared: %q", prefix+suffix, got[prefix+suffix])
						}
					}
				}
			})
		}
	}
}

func writeRestoreReviewTLSFiles(t *testing.T) (string, string) {
	t.Helper()
	server := httptest.NewTLSServer(nil)
	t.Cleanup(server.Close)
	pair := server.TLS.Certificates[0]
	keyDER, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func writeRestoreReviewMismatchedKey(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mismatched-key.pem")
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(path, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRestoreReviewRehearsalHonorsCancellation(t *testing.T) {
	path := restoreReviewSnapshot(t, "[]")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RehearseDB(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatal("rehearsal ignored cancellation")
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := RehearseDB(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("rehearsal ignored the caller's deadline")
	}
}
