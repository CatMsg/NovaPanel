package database

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/CatMsg/NovaPanel/database/model"
)

func TestFreshSchemaAllowsOptionalTLSAndPreloadsProfiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh-optional-tls.db")
	if err := InitDB(path); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	if err := ValidateCurrentSchema(path); err != nil {
		t.Fatalf("validate fresh TLS guards: %v", err)
	}

	for _, table := range []string{"inbounds", "services"} {
		var count int
		if err := GetDB().Raw("SELECT COUNT(*) FROM pragma_foreign_key_list(?)", table).Scan(&count).Error; err != nil {
			t.Fatalf("inspect %s foreign keys: %v", table, err)
		}
		if count != 0 {
			t.Errorf("fresh %s table has %d foreign keys; optional TLS uses tls_id=0", table, count)
		}
	}

	profile := model.Tls{Name: "test", Server: json.RawMessage(`{"enabled":true}`)}
	if err := GetDB().Create(&profile).Error; err != nil {
		t.Fatalf("create TLS profile: %v", err)
	}
	for _, inbound := range []model.Inbound{
		{Type: "direct", Tag: "without-tls", Options: json.RawMessage(`{}`)},
		{Type: "vless", Tag: "with-tls", TlsId: profile.Id, Options: json.RawMessage(`{}`)},
	} {
		if err := GetDB().Create(&inbound).Error; err != nil {
			t.Fatalf("create inbound %s: %v", inbound.Tag, err)
		}
	}

	var withTLS model.Inbound
	if err := GetDB().Preload("Tls").Where("tag = ?", "with-tls").First(&withTLS).Error; err != nil {
		t.Fatalf("preload TLS association: %v", err)
	}
	if withTLS.Tls == nil || withTLS.Tls.Id != profile.Id {
		t.Fatalf("TLS association was not loaded: %#v", withTLS.Tls)
	}
	var withoutTLS model.Inbound
	if err := GetDB().Preload("Tls").Where("tag = ?", "without-tls").First(&withoutTLS).Error; err != nil {
		t.Fatalf("load inbound without TLS: %v", err)
	}
	if withoutTLS.Tls != nil {
		t.Fatalf("unexpected TLS profile for tls_id=0: %#v", withoutTLS.Tls)
	}
}

func TestMigrateOptionalTLSReferencesPreservesRowsAndGuardsReferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-optional-tls.db")
	createLegacyOptionalTLSDatabase(t, path, false)

	applied, err := MigrateOptionalTLSReferences(path)
	if err != nil || !applied {
		t.Fatalf("migration did not run: applied=%v err=%v", applied, err)
	}
	if applied, err := MigrateOptionalTLSReferences(path); err != nil || applied {
		t.Fatalf("migration is not idempotent: applied=%v err=%v", applied, err)
	}

	db, err := sql.Open("sqlite3", "file:"+path+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, table := range []string{"inbounds", "services"} {
		rows, err := db.Query("PRAGMA foreign_key_list(" + table + ")")
		if err != nil {
			t.Fatal(err)
		}
		if rows.Next() {
			_ = rows.Close()
			t.Errorf("%s still has a foreign key", table)
		} else if err := rows.Err(); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		_ = rows.Close()
	}

	for _, query := range []struct {
		desc string
		sql  string
		want int
	}{
		{"inbound rows", "SELECT COUNT(*) FROM inbounds", 2},
		{"service rows", "SELECT COUNT(*) FROM services", 2},
		{"inbound zero TLS sentinel", "SELECT COUNT(*) FROM inbounds WHERE tag='inbound-no-tls' AND tls_id=0", 1},
		{"service zero TLS sentinel", "SELECT COUNT(*) FROM services WHERE tag='service-no-tls' AND tls_id=0", 1},
		{"inbound payload", "SELECT COUNT(*) FROM inbounds WHERE tag='inbound-with-tls' AND addrs=X'0102' AND out_json=X'0304' AND options=X'0506'", 1},
		{"service payload", "SELECT COUNT(*) FROM services WHERE tag='service-with-tls' AND options=X'0708'", 1},
		{"tag indexes", "SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN ('idx_inbounds_tag','idx_services_tag')", 2},
	} {
		var got int
		if err := db.QueryRow(query.sql).Scan(&got); err != nil || got != query.want {
			t.Errorf("%s = %d, want %d (err=%v)", query.desc, got, query.want, err)
		}
	}

	var violations int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("post-migration foreign key check = %d, want 0 (err=%v)", violations, err)
	}

	if _, err := db.Exec("INSERT INTO inbounds(type,tag,tls_id) VALUES ('direct','guard-zero',0)"); err != nil {
		t.Errorf("zero TLS sentinel rejected: %v", err)
	}
	if _, err := db.Exec("INSERT INTO inbounds(type,tag,tls_id) VALUES ('vless','guard-valid',4)"); err != nil {
		t.Errorf("valid TLS reference rejected: %v", err)
	}
	if _, err := db.Exec("INSERT INTO services(type,tag,tls_id) VALUES ('test','guard-zero-service',0)"); err != nil {
		t.Errorf("service zero TLS sentinel rejected: %v", err)
	}
	if _, err := db.Exec("INSERT INTO inbounds(type,tag,tls_id) VALUES ('vless','guard-invalid',999)"); err == nil {
		t.Error("invalid inbound TLS reference was accepted")
	}
	if _, err := db.Exec("UPDATE services SET tls_id=999 WHERE tag='service-no-tls'"); err == nil {
		t.Error("invalid service TLS update was accepted")
	}
	if _, err := db.Exec("DELETE FROM tls WHERE id=4"); err == nil {
		t.Error("referenced TLS profile deletion was accepted")
	}
}

func TestMigrateOptionalTLSReferencesRejectsOrphansWithoutChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-orphan-tls.db")
	createLegacyOptionalTLSDatabase(t, path, true)

	if applied, err := MigrateOptionalTLSReferences(path); err == nil || applied {
		t.Fatalf("orphan TLS reference should stop migration: applied=%v err=%v", applied, err)
	}

	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, table := range []string{"inbounds", "services"} {
		rows, err := db.Query("PRAGMA foreign_key_list(" + table + ")")
		if err != nil {
			t.Fatal(err)
		}
		if !rows.Next() {
			_ = rows.Close()
			t.Errorf("rejected migration modified %s schema", table)
		}
		_ = rows.Close()
	}
	var orphanCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM inbounds WHERE tls_id=999").Scan(&orphanCount); err != nil || orphanCount != 1 {
		t.Fatalf("rejected migration changed orphan row: count=%d err=%v", orphanCount, err)
	}
	var tempTables int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name LIKE '%__np_tls_migration'").Scan(&tempTables); err != nil || tempTables != 0 {
		t.Fatalf("rejected migration left temporary tables: count=%d err=%v", tempTables, err)
	}
}

func createLegacyOptionalTLSDatabase(t *testing.T, path string, withOrphan bool) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	statements := []string{
		"PRAGMA foreign_keys=OFF",
		"CREATE TABLE tls (id INTEGER PRIMARY KEY AUTOINCREMENT)",
		`CREATE TABLE inbounds (
			id INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT, tag TEXT, tls_id INTEGER,
			addrs BLOB, out_json BLOB, options BLOB,
			exclude_from_sub NUMERIC NOT NULL DEFAULT false,
			masque_tls_certificate TEXT NOT NULL DEFAULT '', masque_tls_key TEXT NOT NULL DEFAULT '',
			CONSTRAINT fk_inbounds_tls FOREIGN KEY (tls_id) REFERENCES tls(id),
			CONSTRAINT uni_inbounds_tag UNIQUE (tag)
		)`,
		`CREATE TABLE services (
			id INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT, tag TEXT, tls_id INTEGER, options BLOB,
			CONSTRAINT fk_services_tls FOREIGN KEY (tls_id) REFERENCES tls(id),
			CONSTRAINT uni_services_tag UNIQUE (tag)
		)`,
		"CREATE INDEX idx_inbounds_tag ON inbounds(tag)",
		"CREATE INDEX idx_services_tag ON services(tag)",
		"INSERT INTO tls(id) VALUES (4)",
		"INSERT INTO inbounds(id,type,tag,tls_id,addrs,out_json,options) VALUES (1,'direct','inbound-no-tls',0,X'01',X'02',X'03')",
		"INSERT INTO inbounds(id,type,tag,tls_id,addrs,out_json,options) VALUES (2,'vless','inbound-with-tls',4,X'0102',X'0304',X'0506')",
		"INSERT INTO services(id,type,tag,tls_id,options) VALUES (1,'test','service-no-tls',0,X'01')",
		"INSERT INTO services(id,type,tag,tls_id,options) VALUES (2,'test','service-with-tls',4,X'0708')",
	}
	if withOrphan {
		statements = append(statements, "INSERT INTO inbounds(id,type,tag,tls_id) VALUES (3,'vless','orphan',999)")
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("prepare legacy database: %v\nstatement: %s", err, statement)
		}
	}
}
