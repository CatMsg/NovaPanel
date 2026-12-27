package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/security"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var (
	dbMu sync.RWMutex
	db   *gorm.DB
)

var schemaModels = []any{
	&model.Setting{},
	&model.Tls{},
	&model.Inbound{},
	&model.Outbound{},
	&model.Service{},
	&model.Endpoint{},
	&model.ManagedPortEntry{},
	&model.User{},
	&model.Tokens{},
	&model.Stats{},
	&model.TrafficBudgetSample{},
	&model.Client{},
	&model.Changes{},
}

type schemaIndex struct {
	model any
	name  string
	sql   string
}

var schemaIndexes = []schemaIndex{
	{&model.Setting{}, "idx_settings_key", `CREATE UNIQUE INDEX idx_settings_key ON settings(key)`},
	{&model.User{}, "idx_users_username", `CREATE UNIQUE INDEX idx_users_username ON users(username)`},
	{&model.Client{}, "idx_clients_name", `CREATE INDEX idx_clients_name ON clients(name)`},
	{&model.Client{}, "idx_clients_enable_name", `CREATE INDEX idx_clients_enable_name ON clients(enable, name)`},
	{&model.Inbound{}, "idx_inbounds_tag", `CREATE INDEX idx_inbounds_tag ON inbounds(tag)`},
	{&model.Outbound{}, "idx_outbounds_tag", `CREATE INDEX idx_outbounds_tag ON outbounds(tag)`},
	{&model.Endpoint{}, "idx_endpoints_tag", `CREATE INDEX idx_endpoints_tag ON endpoints(tag)`},
	{&model.ManagedPortEntry{}, "idx_managed_port_lookup", `CREATE INDEX idx_managed_port_lookup ON managed_port_entries(port, scope, owner_id)`},
	{&model.ManagedPortEntry{}, "idx_managed_port_range_lookup", `CREATE INDEX idx_managed_port_range_lookup ON managed_port_entries(port, end_port, scope, owner_id)`},
	{&model.ManagedPortEntry{}, "idx_managed_port_owner_port", `CREATE UNIQUE INDEX idx_managed_port_owner_port ON managed_port_entries(scope, owner_id, port)`},
	{&model.Service{}, "idx_services_tag", `CREATE INDEX idx_services_tag ON services(tag)`},
	{&model.Tokens{}, "idx_tokens_expiry", `CREATE INDEX idx_tokens_expiry ON tokens(expiry)`},
	{&model.Tokens{}, "idx_tokens_user_id", `CREATE INDEX idx_tokens_user_id ON tokens(user_id)`},
	{&model.Changes{}, "idx_changes_date_time", `CREATE INDEX idx_changes_date_time ON changes(date_time)`},
	{&model.Changes{}, "idx_changes_actor_key_date_time", `CREATE INDEX idx_changes_actor_key_date_time ON changes(actor, key, date_time)`},
	{&model.Stats{}, "idx_stats_lookup", `CREATE INDEX idx_stats_lookup ON stats(resource, tag, date_time)`},
	{&model.TrafficBudgetSample{}, "idx_traffic_budget_samples_period_time", `CREATE UNIQUE INDEX idx_traffic_budget_samples_period_time ON traffic_budget_samples(period_start, date_time)`},
	{&model.TrafficBudgetSample{}, "idx_traffic_budget_samples_time", `CREATE INDEX idx_traffic_budget_samples_time ON traffic_budget_samples(date_time)`},
}

func OpenDB(dbPath string) error {
	dir := filepath.Dir(dbPath)
	err := os.MkdirAll(dir, 0o700)
	if err != nil {
		return err
	}
	if err := secureDatabaseFile(dbPath); err != nil {
		return err
	}

	var gormLogger logger.Interface

	if config.IsDebug() {
		gormLogger = logger.Default
	} else {
		gormLogger = logger.Discard
	}

	c := &gorm.Config{
		Logger: gormLogger,
	}
	sep := "?"
	if strings.Contains(dbPath, "?") {
		sep = "&"
	}
	dsn := dbPath + sep + "_busy_timeout=10000&_journal_mode=WAL&_synchronous=NORMAL"
	opened, err := gorm.Open(sqlite.Open(dsn), c)
	if err != nil {
		return err
	}

	sqlDB, err := opened.DB()
	if err != nil {
		return err
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(time.Hour)

	if config.IsDebug() {
		opened = opened.Debug()
	}
	dbMu.Lock()
	previous := db
	db = opened
	dbMu.Unlock()
	if previous != nil {
		if previousSQLDB, err := previous.DB(); err == nil {
			_ = previousSQLDB.Close()
		}
	}
	return nil
}

func secureDatabaseFile(dbPath string) error {
	for {
		info, err := os.Lstat(dbPath)
		if err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("database path must be a regular file, not a symlink or special file: %s", dbPath)
			}
			if err := os.Chmod(dbPath, 0o600); err != nil {
				return fmt.Errorf("secure database file permissions: %w", err)
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect database path: %w", err)
		}

		file, err := os.OpenFile(dbPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("create private database file: %w", err)
		}
		if err := file.Close(); err != nil {
			return fmt.Errorf("close new database file: %w", err)
		}
	}
}

func InitDB(dbPath string) error {
	err := OpenDB(dbPath)
	if err != nil {
		return err
	}
	conn := GetDB()
	return conn.Transaction(func(tx *gorm.DB) error {
		existingTables := 0
		for _, schemaModel := range schemaModels {
			if tx.Migrator().HasTable(schemaModel) {
				existingTables++
			}
		}
		if existingTables == 0 {
			var userTables int64
			if err := tx.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").Scan(&userTables).Error; err != nil {
				return fmt.Errorf("inspect database before initialization: %w", err)
			}
			if userTables != 0 {
				return errors.New("database is not empty and contains no NovaPanel schema; refusing to initialize it")
			}
			if err := tx.Migrator().CreateTable(schemaModels...); err != nil {
				return fmt.Errorf("create fresh database schema: %w", err)
			}
			if err := createIndexes(tx); err != nil {
				return err
			}
			if err := ensureManagedForwardPlanStateTable(tx); err != nil {
				return err
			}
			if _, err := ensureTLSReferenceTriggers(tx); err != nil {
				return err
			}
			if err := ensureSubscriptionAccess(tx); err != nil {
				return err
			}
			return seedFreshDatabase(tx)
		}
		if existingTables != len(schemaModels) {
			return fmt.Errorf("database schema is incomplete (%d/%d tables); automatic schema migration is not supported", existingTables, len(schemaModels))
		}
		if err := validateSchema(tx); err != nil {
			return err
		}
		if err := validateIndexes(tx); err != nil {
			return err
		}
		if err := migrateLegacyAPITokens(tx); err != nil {
			return err
		}
		if err := ensureSubscriptionAccess(tx); err != nil {
			return err
		}
		return ensureManagedForwardPlanStateTable(tx)
	})
}

// This owner-scoped recovery journal is optional in old backups, so keep it
// outside schemaModels and add only this known additive table on open.
func ensureManagedForwardPlanStateTable(tx *gorm.DB) error {
	stateModel := &model.ManagedForwardPlanState{}
	if !tx.Migrator().HasTable(stateModel) {
		if err := tx.Migrator().CreateTable(stateModel); err != nil {
			return fmt.Errorf("create managed forwarding recovery state table: %w", err)
		}
	}
	for _, column := range []string{"id", "host_id", "plan_json", "updated_at"} {
		if !tx.Migrator().HasColumn(stateModel, column) {
			return fmt.Errorf("database schema is missing column managed_forward_plan_states.%s", column)
		}
	}
	return nil
}

// ValidateCurrentSchema opens an existing database read-only and verifies the
// complete current schema. It never creates tables, columns, or indexes.
func ValidateCurrentSchema(dbPath string) error {
	db, closeDB, err := openSchemaDatabase(dbPath, "mode=ro")
	if err != nil {
		return err
	}
	defer closeDB()
	return validateCurrentSchema(db)
}

// CheckForeignKeyIntegrity reports the first unresolved SQLite foreign key.
// SQLite's integrity_check does not include these relational violations.
func CheckForeignKeyIntegrity(ctx context.Context, conn *sql.DB) error {
	rows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("database foreign key check failed: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return rows.Err()
	}
	var table, parent string
	var rowID sql.NullInt64
	var constraintID int
	if err := rows.Scan(&table, &rowID, &parent, &constraintID); err != nil {
		return fmt.Errorf("read database foreign key violation: %w", err)
	}
	if rowID.Valid {
		return fmt.Errorf("database foreign key violation: %s row %d references %s (constraint %d)", table, rowID.Int64, parent, constraintID)
	}
	return fmt.Errorf("database foreign key violation: %s references %s (constraint %d)", table, parent, constraintID)
}

// MigrateMasqueIdentityColumns is kept for callers that use the historical
// name. It applies only the supported additive runtime columns.
func MigrateMasqueIdentityColumns(dbPath string) (bool, error) {
	return MigrateSupportedRuntimeColumns(dbPath)
}

// MigrateSupportedRuntimeColumns upgrades a database only when the known
// additive runtime columns are its sole schema difference. Call on an isolated
// copy or through the offline upgrade command.
func MigrateSupportedRuntimeColumns(dbPath string) (bool, error) {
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

	gormDB, closeDB, err := openSchemaDatabase(dbPath, "mode=rw")
	if err != nil {
		return false, err
	}
	defer closeDB()

	applied := false
	err = gormDB.Transaction(func(tx *gorm.DB) error {
		missing, err := missingSchemaColumns(tx)
		if err != nil {
			return err
		}
		if len(missing) == 0 {
			return validateIndexes(tx)
		}

		runtimeColumns := map[string]string{
			"inbounds.masque_tls_certificate": "ALTER TABLE inbounds ADD COLUMN masque_tls_certificate TEXT NOT NULL DEFAULT ''",
			"inbounds.masque_tls_key":         "ALTER TABLE inbounds ADD COLUMN masque_tls_key TEXT NOT NULL DEFAULT ''",
			"clients.manual_disabled":         "ALTER TABLE clients ADD COLUMN manual_disabled numeric NOT NULL DEFAULT false",
		}
		for _, column := range missing {
			if _, supported := runtimeColumns[column]; !supported {
				return fmt.Errorf("unsupported database schema; missing columns: %s (only supported additive runtime columns can be migrated)", strings.Join(missing, ", "))
			}
		}
		if err := validateIndexes(tx); err != nil {
			return err
		}
		for _, column := range missing {
			if err := tx.Exec(runtimeColumns[column]).Error; err != nil {
				return fmt.Errorf("add runtime column %s: %w", column, err)
			}
			if column == "clients.manual_disabled" {
				// The legacy schema cannot distinguish a quota-disabled account from
				// one disabled by an administrator. Preserve every existing disabled
				// monthly-reset account as manually disabled during the upgrade.
				if err := tx.Exec("UPDATE clients SET manual_disabled = true WHERE enable = false AND auto_reset = true").Error; err != nil {
					return fmt.Errorf("preserve disabled monthly-reset clients: %w", err)
				}
			}
		}
		if err := validateSchema(tx); err != nil {
			return err
		}
		if err := validateIndexes(tx); err != nil {
			return err
		}
		applied = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("apply supported runtime column migration: %w", err)
	}
	return applied, nil
}

func openSchemaDatabase(dbPath, mode string) (*gorm.DB, func(), error) {
	absolute, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, nil, err
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(absolute),
		RawQuery: mode + "&_busy_timeout=3000",
	}).String()
	gormDB, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return nil, nil, err
	}
	sqlDB, err := gormDB.DB()
	if err != nil {
		return nil, nil, err
	}
	return gormDB, func() { _ = sqlDB.Close() }, nil
}

func createIndexes(tx *gorm.DB) error {
	for _, index := range schemaIndexes {
		if err := tx.Exec(index.sql).Error; err != nil {
			return fmt.Errorf("create database index %s: %w", index.name, err)
		}
	}
	return nil
}

func validateSchema(tx *gorm.DB) error {
	missing, err := missingSchemaColumns(tx)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("database schema is missing column %s; automatic schema migration is not supported", missing[0])
	}
	return nil
}

func missingSchemaColumns(tx *gorm.DB) ([]string, error) {
	var missing []string
	for _, schemaModel := range schemaModels {
		statement := &gorm.Statement{DB: tx}
		if err := statement.Parse(schemaModel); err != nil {
			return nil, err
		}
		if !tx.Migrator().HasTable(schemaModel) {
			return nil, fmt.Errorf("database schema is missing table %s; automatic schema migration is not supported", statement.Schema.Table)
		}
		for _, field := range statement.Schema.Fields {
			if field.DBName != "" && !tx.Migrator().HasColumn(schemaModel, field.DBName) {
				missing = append(missing, statement.Schema.Table+"."+field.DBName)
			}
		}
	}
	return missing, nil
}

func validateCurrentSchema(tx *gorm.DB) error {
	if err := validateSchema(tx); err != nil {
		return err
	}
	if err := validateIndexes(tx); err != nil {
		return err
	}
	return validateTLSReferenceTriggers(tx)
}

func validateIndexes(tx *gorm.DB) error {
	for _, index := range schemaIndexes {
		if !tx.Migrator().HasIndex(index.model, index.name) {
			return fmt.Errorf("database schema is missing index %s; automatic schema migration is not supported", index.name)
		}
	}
	return nil
}

func seedFreshDatabase(tx *gorm.DB) error {
	if err := tx.Create(&model.Outbound{Type: "direct", Tag: "direct", Options: json.RawMessage(`{}`)}).Error; err != nil {
		return fmt.Errorf("seed default direct outbound: %w", err)
	}
	password := ""
	if config.IsDevelopmentMode() {
		password = "admin"
	} else {
		var err error
		password, err = security.GenerateRandomPassword()
		if err != nil {
			return fmt.Errorf("generate initial administrator password: %w", err)
		}
	}
	hashedPassword, err := security.HashUserPassword("admin", password)
	if err != nil {
		return fmt.Errorf("hash initial administrator password: %w", err)
	}
	if err := tx.Create(&model.User{Username: "admin", Password: hashedPassword}).Error; err != nil {
		return fmt.Errorf("seed initial administrator: %w", err)
	}
	return nil
}

func GetDB() *gorm.DB {
	dbMu.RLock()
	defer dbMu.RUnlock()
	return db
}

func CloseDB() error {
	dbMu.Lock()
	conn := db
	db = nil
	dbMu.Unlock()
	if conn == nil {
		return nil
	}
	sqlDB, err := conn.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

func IsNotFound(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}

func IsLockedError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "database is locked") ||
		strings.Contains(message, "database table is locked") ||
		strings.Contains(message, "database is busy")
}

func RetryOnLocked(attempts int, delay time.Duration, fn func() error) error {
	if attempts < 1 {
		attempts = 1
	}

	var errs []error
	for attempt := 0; attempt < attempts; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		errs = append(errs, err)
		if !IsLockedError(err) || attempt == attempts-1 {
			break
		}
		time.Sleep(delay)
	}

	return errors.Join(errs...)
}

func WithRetryTx(attempts int, delay time.Duration, fn func(tx *gorm.DB) error) error {
	return RetryOnLocked(attempts, delay, func() error {
		tx := GetDB().Begin()
		if tx.Error != nil {
			return tx.Error
		}

		if err := fn(tx); err != nil {
			tx.Rollback()
			return err
		}

		return tx.Commit().Error
	})
}
