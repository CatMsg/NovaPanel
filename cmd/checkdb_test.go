package cmd

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestCheckRuntimeDatabase(t *testing.T) {
	for _, kind := range []string{"missing", "valid", "wal", "foreign-key", "corrupt", "empty", "unrelated", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "novas.db")
			switch kind {
			case "valid", "wal":
				if err := database.InitDB(path); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = database.CloseDB() }()
				if kind == "wal" {
					if err := database.GetDB().Exec("PRAGMA journal_mode=WAL").Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := database.CloseDB(); err != nil {
					t.Fatal(err)
				}
			case "foreign-key":
				if err := database.InitDB(path); err != nil {
					t.Fatal(err)
				}
				if err := database.CloseDB(); err != nil {
					t.Fatal(err)
				}
				db, err := sql.Open("sqlite3", path)
				if err != nil {
					t.Fatal(err)
				}
				for _, statement := range []string{
					"PRAGMA foreign_keys=OFF",
					"CREATE TABLE check_parent (id INTEGER PRIMARY KEY)",
					"CREATE TABLE check_child (parent_id INTEGER REFERENCES check_parent(id))",
					"INSERT INTO check_child(parent_id) VALUES (404)",
				} {
					if _, err := db.Exec(statement); err != nil {
						t.Fatalf("prepare foreign key violation: %v", err)
					}
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			case "unrelated":
				db, err := sql.Open("sqlite3", path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err := db.Exec("CREATE TABLE unrelated (id INTEGER)"); err != nil {
					t.Fatal(err)
				}
			case "corrupt", "empty":
				var content []byte
				if kind == "corrupt" {
					content = []byte("not sqlite")
				}
				if err := os.WriteFile(path, content, 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("missing.db", path); err != nil {
					t.Fatal(err)
				}
			}
			err := checkRuntimeDatabase(path)
			wantOK := kind == "missing" || kind == "valid" || kind == "wal"
			if kind == "foreign-key" && (err == nil || !strings.Contains(err.Error(), "foreign key violation")) {
				t.Fatalf("expected foreign key violation, got %v", err)
			}
			if (err == nil) != wantOK {
				t.Fatalf("unexpected validation: %v", err)
			}
			if kind == "missing" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("created a database")
				}
			}
		})
	}
}

func TestUpgradeRuntimeDatabaseAppliesStructuralMasquePatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "novas.db")
	if err := database.InitDB(path); err != nil {
		t.Fatal(err)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatal(err)
	}
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"masque_tls_key", "masque_tls_certificate"} {
		if err := conn.Exec("ALTER TABLE inbounds DROP COLUMN " + column).Error; err != nil {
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

	if err := upgradeRuntimeDatabase(path); err != nil {
		t.Fatalf("structural upgrade failed: %v", err)
	}
	if err := checkRuntimeDatabase(path); err != nil {
		t.Fatalf("upgraded database did not pass full validation: %v", err)
	}
}

func TestUpgradeRuntimeDatabaseRetriesFailedMasqueDataMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "retry-masque-migration.db")
	if err := database.InitDB(path); err != nil {
		t.Fatal(err)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"ALTER TABLE inbounds DROP COLUMN masque_tls_key",
		"ALTER TABLE inbounds DROP COLUMN masque_tls_certificate",
		`INSERT INTO inbounds(type,tag,tls_id,addrs,out_json,options,exclude_from_sub) VALUES ('masque','retry-masque',0,CAST('[]' AS BLOB),CAST('{}' AS BLOB),CAST('not-json' AS BLOB),0)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			_ = db.Close()
			t.Fatalf("prepare legacy MASQUE migration failure: %v\nstatement: %s", err, statement)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		err := upgradeRuntimeDatabase(path)
		if err == nil || !strings.Contains(err.Error(), "migrate MASQUE inbound retry-masque") {
			t.Fatalf("upgrade attempt %d should report the pending MASQUE data migration, got %v", attempt, err)
		}
	}

	db, err = sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	validOptions := `{"server":"legacy.example","listen_port":443,"version":[3],"system":false,"mtu":1280,"address":["172.16.0.1/24"]}`
	if _, err := db.Exec("UPDATE inbounds SET options = ? WHERE tag = ?", []byte(validOptions), "retry-masque"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := upgradeRuntimeDatabase(path); err != nil {
		t.Fatalf("retry after repairing the legacy inbound: %v", err)
	}
	if err := database.InitDB(path); err != nil {
		t.Fatal(err)
	}
	defer database.CloseDB()
	var migrated struct {
		TlsId                uint
		MasqueTLSCertificate string
		MasqueTLSKey         string
	}
	if err := database.GetDB().Table("inbounds").Select("tls_id, masque_tls_certificate, masque_tls_key").Where("tag = ?", "retry-masque").Scan(&migrated).Error; err != nil {
		t.Fatal(err)
	}
	if migrated.TlsId != 0 || migrated.MasqueTLSCertificate == "" || migrated.MasqueTLSKey == "" {
		t.Fatalf("repaired legacy inbound was not migrated: %+v", migrated)
	}
}

func TestUpgradeRuntimeDatabaseMigratesOptionalTLSForeignKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-optional-tls.db")
	if err := database.InitDB(path); err != nil {
		t.Fatal(err)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		"PRAGMA foreign_keys=OFF",
		"DROP TRIGGER novapanel_inbounds_tls_insert_guard",
		"DROP TRIGGER novapanel_inbounds_tls_update_guard",
		"DROP TRIGGER novapanel_services_tls_insert_guard",
		"DROP TRIGGER novapanel_services_tls_update_guard",
		"DROP TRIGGER novapanel_tls_delete_guard",
		"DROP TRIGGER novapanel_tls_id_update_guard",
		"DROP INDEX idx_inbounds_tag",
		"DROP INDEX idx_services_tag",
		"ALTER TABLE inbounds RENAME TO inbounds_before_tls_fk",
		"ALTER TABLE services RENAME TO services_before_tls_fk",
		`CREATE TABLE inbounds (
			id INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT, tag TEXT, tls_id INTEGER,
			addrs BLOB, out_json BLOB, options BLOB,
			exclude_from_sub NUMERIC NOT NULL DEFAULT false,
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
		`INSERT INTO tls(id,name,server,client) VALUES (1,'legacy',CAST('{}' AS BLOB),CAST('{}' AS BLOB))`,
		"INSERT INTO inbounds(type,tag,tls_id) VALUES ('vless','legacy-no-tls',0)",
		`INSERT INTO inbounds(type,tag,tls_id,addrs,out_json,options,exclude_from_sub) VALUES ('masque','legacy-masque',1,CAST('[]' AS BLOB),CAST('{}' AS BLOB),CAST('{"server":"legacy.example","listen_port":443,"version":[3],"system":false,"mtu":1280,"address":["172.16.0.1/24"]}' AS BLOB),0)`,
		"INSERT INTO services(type,tag,tls_id) VALUES ('test','legacy-no-tls',0)",
		"DROP TABLE inbounds_before_tls_fk",
		"DROP TABLE services_before_tls_fk",
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			_ = db.Close()
			t.Fatalf("prepare legacy foreign key schema: %v\nstatement: %s", err, statement)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err := upgradeRuntimeDatabase(path); err != nil {
		t.Fatalf("upgrade legacy optional TLS schema: %v", err)
	}
	if err := checkRuntimeDatabase(path); err != nil {
		t.Fatalf("migrated database failed checkdb: %v", err)
	}
	if err := database.InitDB(path); err != nil {
		t.Fatalf("open migrated runtime database: %v", err)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatal(err)
	}

	readOnly, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	for _, table := range []string{"inbounds", "services"} {
		rows, err := readOnly.Query("PRAGMA foreign_key_list(" + table + ")")
		if err != nil {
			t.Fatal(err)
		}
		if rows.Next() {
			_ = rows.Close()
			t.Errorf("%s still has a foreign key after upgrade", table)
		}
		_ = rows.Close()
	}
	for _, table := range []string{"inbounds", "services"} {
		var count int
		if err := readOnly.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE tag='legacy-no-tls' AND tls_id=0").Scan(&count); err != nil || count != 1 {
			t.Errorf("%s tls_id=0 row was not preserved: count=%d err=%v", table, count, err)
		}
	}
	var masque struct {
		TlsId                uint
		MasqueTLSCertificate string
		MasqueTLSKey         string
	}
	if err := readOnly.QueryRow("SELECT tls_id, masque_tls_certificate, masque_tls_key FROM inbounds WHERE tag='legacy-masque'").Scan(&masque.TlsId, &masque.MasqueTLSCertificate, &masque.MasqueTLSKey); err != nil {
		t.Fatal(err)
	}
	if masque.TlsId != 0 || masque.MasqueTLSCertificate == "" || masque.MasqueTLSKey == "" {
		t.Fatalf("legacy MASQUE inbound was not migrated after foreign-key removal: %+v", masque)
	}
}
