package database

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"

	"gorm.io/gorm"
)

type tlsReferenceTrigger struct {
	name string
	sql  string
}

var tlsReferenceTriggers = []tlsReferenceTrigger{
	{
		name: "novapanel_inbounds_tls_insert_guard",
		sql: `CREATE TRIGGER novapanel_inbounds_tls_insert_guard
BEFORE INSERT ON inbounds
WHEN NEW.tls_id <> 0 AND NOT EXISTS (SELECT 1 FROM tls WHERE id = NEW.tls_id)
BEGIN
	SELECT RAISE(ABORT, 'inbound TLS profile does not exist');
END`,
	},
	{
		name: "novapanel_inbounds_tls_update_guard",
		sql: `CREATE TRIGGER novapanel_inbounds_tls_update_guard
BEFORE UPDATE OF tls_id ON inbounds
WHEN NEW.tls_id <> 0 AND NOT EXISTS (SELECT 1 FROM tls WHERE id = NEW.tls_id)
BEGIN
	SELECT RAISE(ABORT, 'inbound TLS profile does not exist');
END`,
	},
	{
		name: "novapanel_services_tls_insert_guard",
		sql: `CREATE TRIGGER novapanel_services_tls_insert_guard
BEFORE INSERT ON services
WHEN NEW.tls_id <> 0 AND NOT EXISTS (SELECT 1 FROM tls WHERE id = NEW.tls_id)
BEGIN
	SELECT RAISE(ABORT, 'service TLS profile does not exist');
END`,
	},
	{
		name: "novapanel_services_tls_update_guard",
		sql: `CREATE TRIGGER novapanel_services_tls_update_guard
BEFORE UPDATE OF tls_id ON services
WHEN NEW.tls_id <> 0 AND NOT EXISTS (SELECT 1 FROM tls WHERE id = NEW.tls_id)
BEGIN
	SELECT RAISE(ABORT, 'service TLS profile does not exist');
END`,
	},
	{
		name: "novapanel_tls_delete_guard",
		sql: `CREATE TRIGGER novapanel_tls_delete_guard
BEFORE DELETE ON tls
WHEN EXISTS (SELECT 1 FROM inbounds WHERE tls_id = OLD.id AND tls_id <> 0)
	OR EXISTS (SELECT 1 FROM services WHERE tls_id = OLD.id AND tls_id <> 0)
BEGIN
	SELECT RAISE(ABORT, 'TLS profile is still referenced');
END`,
	},
	{
		name: "novapanel_tls_id_update_guard",
		sql: `CREATE TRIGGER novapanel_tls_id_update_guard
BEFORE UPDATE OF id ON tls
WHEN NEW.id <> OLD.id AND (
	EXISTS (SELECT 1 FROM inbounds WHERE tls_id = OLD.id AND tls_id <> 0)
	OR EXISTS (SELECT 1 FROM services WHERE tls_id = OLD.id AND tls_id <> 0)
)
BEGIN
	SELECT RAISE(ABORT, 'TLS profile is still referenced');
END`,
	},
}

type optionalTLSReferenceTable struct {
	name          string
	tempName      string
	indexName     string
	columns       []string
	createTempSQL string
}

var optionalTLSReferenceTables = []optionalTLSReferenceTable{
	{
		name:      "inbounds",
		tempName:  "inbounds__np_tls_migration",
		indexName: "idx_inbounds_tag",
		columns:   []string{"id", "type", "tag", "tls_id", "addrs", "out_json", "options", "exclude_from_sub", "masque_tls_certificate", "masque_tls_key"},
		createTempSQL: `CREATE TABLE inbounds__np_tls_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			type TEXT,
			tag TEXT,
			tls_id INTEGER,
			addrs BLOB,
			out_json BLOB,
			options BLOB,
			exclude_from_sub NUMERIC NOT NULL DEFAULT false,
			masque_tls_certificate TEXT NOT NULL DEFAULT '',
			masque_tls_key TEXT NOT NULL DEFAULT '',
			CONSTRAINT uni_inbounds_tag UNIQUE (tag)
		)`,
	},
	{
		name:      "services",
		tempName:  "services__np_tls_migration",
		indexName: "idx_services_tag",
		columns:   []string{"id", "type", "tag", "tls_id", "options"},
		createTempSQL: `CREATE TABLE services__np_tls_migration (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			type TEXT,
			tag TEXT,
			tls_id INTEGER,
			options BLOB,
			CONSTRAINT uni_services_tag UNIQUE (tag)
		)`,
	},
}

type sqliteForeignKeyRow struct {
	ID    int    `gorm:"column:id"`
	Seq   int    `gorm:"column:seq"`
	Table string `gorm:"column:table"`
	From  string `gorm:"column:from"`
	To    string `gorm:"column:to"`
}

type sqliteColumnRow struct {
	Name string `gorm:"column:name"`
}

type sqliteSchemaObject struct {
	Type string `gorm:"column:type"`
	Name string `gorm:"column:name"`
}

// MigrateOptionalTLSReferences removes the incompatible SQLite foreign keys
// for optional TLS references. The application uses tls_id=0 to mean "no TLS",
// so these columns cannot be ordinary foreign keys. Triggers retain referential
// checks for nonzero IDs while allowing the established zero sentinel.
func MigrateOptionalTLSReferences(dbPath string) (bool, error) {
	info, err := os.Lstat(dbPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return false, errors.New("database must be a non-empty regular file")
	}

	db, closeDB, err := openSchemaDatabase(dbPath, "mode=rw")
	if err != nil {
		return false, err
	}
	defer closeDB()

	var applied bool
	err = db.Transaction(func(tx *gorm.DB) error {
		for _, table := range []string{"tls", "inbounds", "services"} {
			if !tx.Migrator().HasTable(table) {
				return nil
			}
		}
		for _, table := range optionalTLSReferenceTables {
			if !tx.Migrator().HasTable(table.name) {
				continue
			}
			hasTLSForeignKey, err := inspectOptionalTLSReferenceTable(tx, table)
			if err != nil {
				return err
			}
			if hasTLSForeignKey {
				if err := rebuildOptionalTLSReferenceTable(tx, table); err != nil {
					return err
				}
				applied = true
			}
		}

		triggersAdded, err := ensureTLSReferenceTriggers(tx)
		if err != nil {
			return err
		}
		applied = applied || triggersAdded
		return validateTLSReferenceTriggers(tx)
	})
	if err != nil {
		return false, fmt.Errorf("migrate optional TLS references: %w", err)
	}
	return applied, nil
}

func inspectOptionalTLSReferenceTable(tx *gorm.DB, table optionalTLSReferenceTable) (bool, error) {
	var columns []sqliteColumnRow
	if err := tx.Raw("PRAGMA table_info(" + table.name + ")").Scan(&columns).Error; err != nil {
		return false, fmt.Errorf("inspect %s columns: %w", table.name, err)
	}
	if len(columns) != len(table.columns) {
		return false, fmt.Errorf("unsupported %s schema: expected %d columns, found %d", table.name, len(table.columns), len(columns))
	}
	expectedColumns := make(map[string]bool, len(table.columns))
	for _, name := range table.columns {
		expectedColumns[name] = true
	}
	for _, column := range columns {
		if !expectedColumns[column.Name] {
			return false, fmt.Errorf("unsupported %s schema: unexpected column %q", table.name, column.Name)
		}
		delete(expectedColumns, column.Name)
	}
	if len(expectedColumns) != 0 {
		for name := range expectedColumns {
			return false, fmt.Errorf("unsupported %s schema: missing column %q", table.name, name)
		}
	}

	var foreignKeys []sqliteForeignKeyRow
	if err := tx.Raw("PRAGMA foreign_key_list(" + table.name + ")").Scan(&foreignKeys).Error; err != nil {
		return false, fmt.Errorf("inspect %s foreign keys: %w", table.name, err)
	}
	if len(foreignKeys) > 1 {
		return false, fmt.Errorf("unsupported %s schema: multiple foreign keys would be lost", table.name)
	}
	if len(foreignKeys) == 1 {
		foreignKey := foreignKeys[0]
		if foreignKey.Table != "tls" || foreignKey.From != "tls_id" || foreignKey.To != "id" {
			return false, fmt.Errorf("unsupported %s schema: foreign key %s.%s -> %s.%s would be lost", table.name, table.name, foreignKey.From, foreignKey.Table, foreignKey.To)
		}
	}

	if err := rejectUnknownOptionalTLSObjects(tx, table); err != nil {
		return false, err
	}
	if err := rejectMissingPositiveTLSReferences(tx, table.name); err != nil {
		return false, err
	}
	if len(foreignKeys) == 0 {
		return false, nil
	}
	return true, nil
}

func rejectUnknownOptionalTLSObjects(tx *gorm.DB, table optionalTLSReferenceTable) error {
	var objects []sqliteSchemaObject
	if err := tx.Raw(`SELECT type, name FROM sqlite_master
		WHERE tbl_name = ? AND type IN ('index', 'trigger') AND sql IS NOT NULL`, table.name).Scan(&objects).Error; err != nil {
		return fmt.Errorf("inspect %s indexes and triggers: %w", table.name, err)
	}
	allowedTriggers := map[string]bool{}
	for _, trigger := range tlsReferenceTriggers {
		if strings.Contains(trigger.sql, " ON "+table.name+"\n") {
			allowedTriggers[trigger.name] = true
		}
	}
	for _, object := range objects {
		switch object.Type {
		case "index":
			if object.Name != table.indexName {
				return fmt.Errorf("unsupported %s schema: extra index %s would be lost", table.name, object.Name)
			}
		case "trigger":
			if !allowedTriggers[object.Name] {
				return fmt.Errorf("unsupported %s schema: extra trigger %s would be lost", table.name, object.Name)
			}
		}
	}
	return nil
}

func rejectMissingPositiveTLSReferences(tx *gorm.DB, tableName string) error {
	var count int64
	query := "SELECT COUNT(*) FROM " + tableName + " AS source LEFT JOIN tls AS profile ON profile.id = source.tls_id WHERE source.tls_id <> 0 AND profile.id IS NULL"
	if err := tx.Raw(query).Scan(&count).Error; err != nil {
		return fmt.Errorf("validate %s TLS references: %w", tableName, err)
	}
	if count != 0 {
		return fmt.Errorf("unsupported data in %s: %d nonzero TLS references do not exist", tableName, count)
	}
	return nil
}

func rebuildOptionalTLSReferenceTable(tx *gorm.DB, table optionalTLSReferenceTable) error {
	var tempExists int64
	if err := tx.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table.tempName).Scan(&tempExists).Error; err != nil {
		return fmt.Errorf("check migration table %s: %w", table.tempName, err)
	}
	if tempExists != 0 {
		return fmt.Errorf("temporary migration table %s already exists", table.tempName)
	}
	var dependentViews int64
	if err := tx.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='view' AND lower(sql) LIKE ?", "%"+strings.ToLower(table.name)+"%").Scan(&dependentViews).Error; err != nil {
		return fmt.Errorf("inspect views depending on %s: %w", table.name, err)
	}
	if dependentViews != 0 {
		return fmt.Errorf("unsupported %s schema: dependent views would need migration", table.name)
	}

	columnList := strings.Join(table.columns, ", ")
	if err := tx.Exec(table.createTempSQL).Error; err != nil {
		return fmt.Errorf("create migrated %s table: %w", table.name, err)
	}
	if err := tx.Exec("INSERT INTO " + table.tempName + " (" + columnList + ") SELECT " + columnList + " FROM " + table.name).Error; err != nil {
		return fmt.Errorf("copy %s rows: %w", table.name, err)
	}
	if err := tx.Exec("DROP TABLE " + table.name).Error; err != nil {
		return fmt.Errorf("replace %s table: %w", table.name, err)
	}
	if err := tx.Exec("ALTER TABLE " + table.tempName + " RENAME TO " + table.name).Error; err != nil {
		return fmt.Errorf("rename migrated %s table: %w", table.name, err)
	}
	if err := tx.Exec("CREATE INDEX " + table.indexName + " ON " + table.name + "(tag)").Error; err != nil {
		return fmt.Errorf("recreate %s index: %w", table.name, err)
	}
	return nil
}

func ensureTLSReferenceTriggers(tx *gorm.DB) (bool, error) {
	added := false
	for _, trigger := range tlsReferenceTriggers {
		var existing string
		err := tx.Raw("SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?", trigger.name).Row().Scan(&existing)
		if err == nil {
			if normalizeSQLiteSQL(existing) != normalizeSQLiteSQL(trigger.sql) {
				return added, fmt.Errorf("trigger %s has unexpected SQL", trigger.name)
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return added, fmt.Errorf("inspect trigger %s: %w", trigger.name, err)
		}
		if err := tx.Exec(trigger.sql).Error; err != nil {
			return added, fmt.Errorf("create trigger %s: %w", trigger.name, err)
		}
		added = true
	}
	return added, nil
}

func validateTLSReferenceTriggers(tx *gorm.DB) error {
	for _, trigger := range tlsReferenceTriggers {
		var existing string
		if err := tx.Raw("SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?", trigger.name).Row().Scan(&existing); err != nil {
			return fmt.Errorf("missing TLS reference guard %s: %w", trigger.name, err)
		}
		if normalizeSQLiteSQL(existing) != normalizeSQLiteSQL(trigger.sql) {
			return fmt.Errorf("TLS reference guard %s does not match expected definition", trigger.name)
		}
	}
	return nil
}

func normalizeSQLiteSQL(sql string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(strings.TrimSuffix(sql, ";")))), " ")
}
