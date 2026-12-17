package database

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/logger"
	"github.com/CatMsg/NovaPanel/util/common"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// MaxDatabaseBackupSize is the maximum size of an imported database snapshot.
const MaxDatabaseBackupSize int64 = 1 << 30
const restoreValidationTimeout = 3 * time.Minute
const maxRestoreTLSFileSize int64 = 4 << 20
const MaxRestoreSettingValueBytes int64 = 32 << 20
const maxRestoreSettingsTotalBytes int64 = 64 << 20
const MaxRestoreJSONColumnBytes int64 = 32 << 20
const maxRestoreSettingsRows int64 = 10000
const maxRestoreSettingKeyBytes int64 = 4 << 10

// RestoreSnapshotConfigValidator checks generated runtime configuration from
// an isolated restore copy before it can replace the live database.
type RestoreSnapshotConfigValidator func(context.Context, string) error

type restoreConflictReview struct {
	Checked   bool                  `json:"ssh_conflict_check"`
	CheckNote string                `json:"ssh_conflict_check_error,omitempty"`
	Conflicts []restorePortConflict `json:"restore_conflicts"`
}

var requestRestartAfterDatabaseRestore = SendSighup

func CreateDBBackup(exclude string) (string, func(), error) {
	return CreateDBBackupContext(context.Background(), exclude)
}

func CreateDBBackupContext(ctx context.Context, exclude string) (string, func(), error) {
	exclude_changes, exclude_stats := false, false
	for _, table := range strings.Split(exclude, ",") {
		if table == "changes" {
			exclude_changes = true
		} else if table == "stats" {
			exclude_stats = true
		}
	}

	// VACUUM creates its output with the process umask. A private directory
	// protects the snapshot even before we can chmod the finished file.
	dir, err := os.MkdirTemp("", ".novapanel-backup-*")
	if err != nil {
		return "", nil, err
	}
	dbPath := filepath.Join(dir, "snapshot.db")
	cleanup := func() {
		_ = os.Remove(dbPath)
		removeSQLiteSidecars(dbPath)
		_ = os.Remove(dir)
	}
	conn := GetDB()
	if conn == nil {
		cleanup()
		return "", nil, errors.New("database is not initialized")
	}
	if err := conn.WithContext(ctx).Exec("VACUUM INTO ?", dbPath).Error; err != nil {
		cleanup()
		return "", nil, err
	}
	if err := os.Chmod(dbPath, 0o600); err != nil {
		cleanup()
		return "", nil, err
	}

	backupDb, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		cleanup()
		return "", nil, err
	}
	bdb, err := backupDb.DB()
	if err != nil {
		cleanup()
		return "", nil, err
	}
	closeAndCleanup := func() {
		_ = bdb.Close()
		cleanup()
	}
	backupDb = backupDb.WithContext(ctx)
	// Never export credentials capable of uploading or deleting remote backups.
	// VACUUM below also removes deleted values from SQLite free pages.
	if err := backupDb.Exec("UPDATE settings SET value = '' WHERE key LIKE 'remoteBackup%'").Error; err != nil {
		closeAndCleanup()
		return "", nil, err
	}
	// The recovery journal describes this host's applied firewall rules.
	// Remove it from the private copy before VACUUM, including for remote backups.
	if err := clearBackupForwardingState(backupDb); err != nil {
		closeAndCleanup()
		return "", nil, err
	}
	if exclude_stats {
		if err := backupDb.Exec("DELETE FROM stats").Error; err != nil {
			closeAndCleanup()
			return "", nil, err
		}
		if err := backupDb.Exec("DELETE FROM traffic_budget_samples").Error; err != nil {
			closeAndCleanup()
			return "", nil, err
		}
	}
	if exclude_changes {
		if err := backupDb.Exec("DELETE FROM changes").Error; err != nil {
			closeAndCleanup()
			return "", nil, err
		}
	}
	{
		if err := backupDb.Exec("VACUUM").Error; err != nil {
			closeAndCleanup()
			return "", nil, err
		}
	}
	if err := bdb.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return dbPath, cleanup, nil
}

func clearBackupForwardingState(db *gorm.DB) error {
	// Older snapshots predate the optional recovery table.
	var count int64
	if err := db.Raw("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ? COLLATE NOCASE", "managed_forward_plan_states").Scan(&count).Error; err != nil {
		return fmt.Errorf("inspect firewall recovery state in backup: %w", err)
	}
	if count != 0 {
		if err := db.Where("1 = 1").Delete(&model.ManagedForwardPlanState{}).Error; err != nil {
			return fmt.Errorf("clear host-specific firewall recovery state in backup: %w", err)
		}
	}
	return nil
}

// RehearseDB opens only the caller's isolated snapshot, read-only and immutable.
// It accepts only the known additive runtime columns which ImportDB can then
// migrate on its private copy. It neither sanitizes settings nor initializes DBs.
func RehearseDB(ctx context.Context, path string) (map[string]int64, error) {
	ctx, cancel := context.WithTimeout(ctx, restoreValidationTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	conn, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, errors.New("cannot open rehearsal database")
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	var integrity string
	if err := conn.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil || integrity != "ok" {
		return nil, errors.New("SQLite quick_check failed")
	}
	// Restore checks index consistency too; quick_check alone can accept an
	// artifact that import rejects after it has displaced older recovery points.
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		return nil, errors.New("SQLite integrity_check failed")
	}
	schemaDB, err := gorm.Open(sqlite.Open(u.String()), &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		return nil, errors.New("cannot open backup schema read-only")
	}
	schemaSQL, err := schemaDB.DB()
	if err != nil {
		return nil, errors.New("cannot inspect backup schema")
	}
	schemaSQL.SetMaxOpenConns(1)
	defer schemaSQL.Close()
	if err := validateRestoreSchema(schemaDB.WithContext(ctx)); err != nil {
		return nil, fmt.Errorf("backup schema is not current: %w", err)
	}
	if err := validateIndexes(schemaDB.WithContext(ctx)); err != nil {
		return nil, fmt.Errorf("backup indexes are not current: %w", err)
	}
	required := map[string]string{
		"settings": "id,key,value", "users": "id,username,password",
		"inbounds": "id,type,tag,options", "outbounds": "id,type,tag,options",
		"endpoints": "id,type,tag,options", "clients": "id,name,config,inbounds",
	}
	report := make(map[string]int64)
	for table, columns := range required {
		var kind string
		if err := conn.QueryRowContext(ctx, "SELECT type FROM sqlite_master WHERE name = ?", table).Scan(&kind); err != nil || kind != "table" {
			return nil, fmt.Errorf("backup schema missing table %s", table)
		}
		// All identifiers originate in the fixed allowlist above, never the file.
		rows, err := conn.QueryContext(ctx, "SELECT "+columns+" FROM "+table+" LIMIT 0")
		if err != nil {
			return nil, fmt.Errorf("backup schema incompatible table %s", table)
		}
		_ = rows.Close()
		// Names alone are insufficient: reject lookalike tables with incompatible
		// SQLite column declarations, including a non-primary-key id.
		info, err := conn.QueryContext(ctx, "PRAGMA table_info("+table+")")
		if err != nil {
			return nil, errors.New("backup schema inspection failed")
		}
		types := map[string]string{}
		primaryID := false
		for info.Next() {
			var cid, notNull, pk int
			var name, kind string
			var defaultValue interface{}
			if err := info.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
				_ = info.Close()
				return nil, errors.New("backup schema inspection failed")
			}
			types[name] = strings.ToLower(kind)
			if name == "id" && pk == 1 {
				primaryID = true
			}
		}
		infoErr := info.Err()
		_ = info.Close()
		if infoErr != nil {
			return nil, errors.New("backup schema inspection failed")
		}
		for _, column := range strings.Split(columns, ",") {
			expected := "text"
			if column == "id" {
				expected = "integer"
			}
			if column == "options" || column == "config" || column == "inbounds" {
				expected = "blob"
			}
			if types[column] != expected || !primaryID {
				return nil, fmt.Errorf("backup schema incompatible table %s", table)
			}
		}
		var count int64
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil {
			return nil, errors.New("backup row count failed")
		}
		report[table] = count
	}
	var fleetConfigBytes sql.NullInt64
	var fleetConfigCount int64
	err = conn.QueryRowContext(ctx, "SELECT count(*), MAX(length(CAST(value AS BLOB))) FROM settings WHERE key = ?", "fleetServers").Scan(&fleetConfigCount, &fleetConfigBytes)
	if err == nil {
		if fleetConfigCount > 0 && !fleetConfigBytes.Valid {
			return nil, errors.New("backup fleet configuration is invalid")
		}
		if fleetConfigBytes.Valid && fleetConfigBytes.Int64 > MaxFleetConfigBytes {
			return nil, fmt.Errorf("backup fleet configuration exceeds %d bytes", MaxFleetConfigBytes)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("backup fleet configuration inspection failed")
	}
	requiredSettingKeys := CurrentRequiredSettingKeys()
	settingPlaceholders := strings.TrimSuffix(strings.Repeat("?,", len(requiredSettingKeys)), ",")
	settingArgs := make([]any, len(requiredSettingKeys))
	for index, key := range requiredSettingKeys {
		settingArgs[index] = key
	}
	var settingsRows, settingsTotalBytes, largestSettingBytes, largestSettingKeyBytes int64
	settingsSizeQuery := "SELECT count(*), COALESCE(SUM(length(CAST(COALESCE(key, '') AS BLOB)) + length(CAST(COALESCE(value, '') AS BLOB))), 0), COALESCE(MAX(length(CAST(COALESCE(value, '') AS BLOB))), 0), COALESCE(MAX(length(CAST(COALESCE(key, '') AS BLOB))), 0) FROM settings"
	if err := conn.QueryRowContext(ctx, settingsSizeQuery).Scan(&settingsRows, &settingsTotalBytes, &largestSettingBytes, &largestSettingKeyBytes); err != nil {
		return nil, errors.New("backup settings size inspection failed")
	}
	if settingsRows > maxRestoreSettingsRows {
		return nil, fmt.Errorf("backup settings exceed %d rows", maxRestoreSettingsRows)
	}
	if largestSettingBytes > MaxRestoreSettingValueBytes {
		return nil, fmt.Errorf("backup setting exceeds %d bytes", MaxRestoreSettingValueBytes)
	}
	if largestSettingKeyBytes > maxRestoreSettingKeyBytes {
		return nil, fmt.Errorf("backup setting key exceeds %d bytes", maxRestoreSettingKeyBytes)
	}
	if settingsTotalBytes > maxRestoreSettingsTotalBytes {
		return nil, fmt.Errorf("backup settings exceed %d bytes", maxRestoreSettingsTotalBytes)
	}
	settingRows, err := conn.QueryContext(ctx, "SELECT key, value FROM settings WHERE key IN ("+settingPlaceholders+")", settingArgs...)
	if err != nil {
		return nil, errors.New("backup settings inspection failed")
	}
	presentSettings := make(map[string]struct{})
	settingValues := make(map[string]string)
	for settingRows.Next() {
		var key, value string
		if err := settingRows.Scan(&key, &value); err != nil {
			_ = settingRows.Close()
			return nil, errors.New("backup settings inspection failed")
		}
		presentSettings[key] = struct{}{}
		settingValues[key] = value
	}
	if err := settingRows.Err(); err != nil {
		_ = settingRows.Close()
		return nil, errors.New("backup settings inspection failed")
	}
	if err := settingRows.Close(); err != nil {
		return nil, errors.New("backup settings inspection failed")
	}
	for _, key := range requiredSettingKeys {
		if _, exists := presentSettings[key]; !exists {
			return nil, fmt.Errorf("backup settings are incomplete: missing %s", key)
		}
	}
	if err := validateBackupJSONColumns(ctx, conn); err != nil {
		return nil, err
	}
	if strings.TrimSpace(settingValues["secret"]) == "" {
		return nil, errors.New("backup session signing secret is empty")
	}
	if _, err := strconv.ParseBool(settingValues["maintenanceMode"]); err != nil {
		return nil, errors.New("backup maintenance mode is invalid")
	}
	if err := config.ValidateSessionMaxAge(settingValues["sessionMaxAge"]); err != nil {
		return nil, fmt.Errorf("backup settings: %w", err)
	}
	if err := config.ValidateSubUpdates(settingValues["subUpdates"]); err != nil {
		return nil, fmt.Errorf("backup settings: %w", err)
	}
	zone := settingValues["timeLocation"]
	if _, err := time.LoadLocation(zone); zone == "" || err != nil {
		return nil, errors.New("backup time zone setting is invalid")
	}
	webPort, webPortErr := strconv.Atoi(settingValues["webPort"])
	subPort, subPortErr := strconv.Atoi(settingValues["subPort"])
	if webPortErr != nil || subPortErr != nil || webPort < 1 || webPort > 65535 || subPort < 1 || subPort > 65535 || webPort == subPort {
		return nil, errors.New("backup panel ports are invalid")
	}
	for _, key := range []string{"webPath", "subPath"} {
		path := config.NormalizeRoutePathPrefix(settingValues[key])
		if err := config.ValidateRoutePathPrefix(path); err != nil {
			return nil, fmt.Errorf("backup %s is invalid", key)
		}
	}
	var storedConfig map[string]json.RawMessage
	if err := json.Unmarshal([]byte(settingValues["config"]), &storedConfig); err != nil || storedConfig == nil {
		return nil, errors.New("backup sing-box base config is invalid")
	}
	for _, setting := range []struct {
		key  string
		kind backupJSONKind
	}{
		{key: "remoteBackupConfig", kind: backupJSONObject},
		{key: "remoteBackupState", kind: backupJSONObject},
		{key: "outboundFailover", kind: backupJSONArray},
		{key: "subJsonExt", kind: backupJSONObject},
	} {
		value := strings.TrimSpace(settingValues[setting.key])
		if value != "" && !validBackupJSON([]byte(value), setting.kind) {
			return nil, fmt.Errorf("backup %s setting is invalid", setting.key)
		}
		if value != "" && !validBackupJSONSetting(setting.key, []byte(value)) {
			return nil, fmt.Errorf("backup %s setting is invalid", setting.key)
		}
	}
	rows, err := conn.QueryContext(ctx, "SELECT value FROM settings WHERE key = ?", "fleetServers")
	if err != nil {
		return nil, errors.New("backup settings inspection failed")
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var raw sql.NullString
		if err := rows.Scan(&raw); err != nil {
			return nil, errors.New("backup settings inspection failed")
		}
		if value := strings.TrimSpace(raw.String); value != "" {
			if len(value) > MaxFleetConfigBytes {
				return nil, fmt.Errorf("backup fleet configuration exceeds %d bytes", MaxFleetConfigBytes)
			}
			var fleet []map[string]interface{}
			if err := json.Unmarshal([]byte(value), &fleet); err != nil {
				return nil, errors.New("backup fleet configuration is invalid")
			}
			if fleet == nil {
				return nil, errors.New("backup fleet configuration must be an array")
			}
			if len(fleet) > MaxFleetServers {
				return nil, fmt.Errorf("backup fleet configuration exceeds %d servers", MaxFleetServers)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("backup settings inspection failed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return report, nil
}

func validateRestoreSchema(conn *gorm.DB) error {
	missing, err := missingSchemaColumns(conn)
	if err != nil {
		return err
	}
	knownLegacyColumns := map[string]struct{}{
		"inbounds.masque_tls_certificate": {},
		"inbounds.masque_tls_key":         {},
		"clients.manual_disabled":         {},
	}
	for _, column := range missing {
		if _, ok := knownLegacyColumns[column]; !ok {
			return fmt.Errorf("database schema is missing column %s; automatic schema migration is not supported", column)
		}
	}
	return validateIndexes(conn)
}

type backupJSONKind uint8

const (
	backupJSONAny backupJSONKind = iota
	backupJSONObject
	backupJSONArray
)

type backupJSONColumn struct {
	table  string
	column string
	kind   backupJSONKind
}

var backupJSONColumns = []backupJSONColumn{
	{table: "tls", column: "server", kind: backupJSONObject},
	{table: "tls", column: "client", kind: backupJSONObject},
	{table: "inbounds", column: "addrs", kind: backupJSONArray},
	{table: "inbounds", column: "out_json", kind: backupJSONObject},
	{table: "inbounds", column: "options", kind: backupJSONObject},
	{table: "outbounds", column: "options", kind: backupJSONObject},
	{table: "services", column: "options", kind: backupJSONObject},
	{table: "endpoints", column: "options", kind: backupJSONObject},
	{table: "endpoints", column: "ext", kind: backupJSONObject},
	{table: "clients", column: "config", kind: backupJSONObject},
	{table: "clients", column: "inbounds", kind: backupJSONArray},
	{table: "clients", column: "links", kind: backupJSONArray},
	{table: "clients", column: "history", kind: backupJSONArray},
	{table: "changes", column: "obj", kind: backupJSONAny},
}

// Empty and JSON null values are retained for compatibility with older rows.
// Non-empty values must match the root JSON type consumed by the panel.
func validateBackupJSONColumns(ctx context.Context, conn *sql.DB) error {
	if err := validateBackupJSONColumnSizes(ctx, conn); err != nil {
		return err
	}
	for _, field := range backupJSONColumns {
		query := "SELECT " + field.column + " FROM " + field.table
		rows, err := conn.QueryContext(ctx, query)
		if err != nil {
			return errors.New("backup configuration inspection failed")
		}
		for rows.Next() {
			if err := ctx.Err(); err != nil {
				_ = rows.Close()
				return err
			}
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				_ = rows.Close()
				return errors.New("backup configuration inspection failed")
			}
			if len(bytes.TrimSpace(raw)) > 0 && (!validBackupJSON(raw, field.kind) || !validBackupJSONColumnValue(field, raw)) {
				_ = rows.Close()
				return fmt.Errorf("backup %s.%s JSON is invalid", field.table, field.column)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return errors.New("backup configuration inspection failed")
		}
		if err := rows.Close(); err != nil {
			return errors.New("backup configuration inspection failed")
		}
	}
	return nil
}

// Check stored byte lengths in SQLite before scanning JSON blobs into Go memory.
func validateBackupJSONColumnSizes(ctx context.Context, conn *sql.DB) error {
	tableFields := make(map[string][]backupJSONColumn)
	var tables []string
	for _, field := range backupJSONColumns {
		if _, ok := tableFields[field.table]; !ok {
			tables = append(tables, field.table)
		}
		tableFields[field.table] = append(tableFields[field.table], field)
	}
	for _, table := range tables {
		if err := ctx.Err(); err != nil {
			return err
		}
		fields := tableFields[table]
		expressions := make([]string, len(fields))
		maxBytes := make([]sql.NullInt64, len(fields))
		destinations := make([]any, len(fields))
		for index, field := range fields {
			expressions[index] = "MAX(length(CAST(" + field.column + " AS BLOB)))"
			destinations[index] = &maxBytes[index]
		}
		query := "SELECT " + strings.Join(expressions, ", ") + " FROM " + table
		if err := conn.QueryRowContext(ctx, query).Scan(destinations...); err != nil {
			return errors.New("backup configuration size inspection failed")
		}
		for index, size := range maxBytes {
			if size.Valid && size.Int64 > MaxRestoreJSONColumnBytes {
				field := fields[index]
				return fmt.Errorf("backup %s.%s exceeds %d bytes", field.table, field.column, MaxRestoreJSONColumnBytes)
			}
		}
	}
	return nil
}

func validBackupJSONColumnValue(field backupJSONColumn, raw []byte) bool {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return true
	}
	switch field.table + "." + field.column {
	case "inbounds.addrs":
		var addresses []map[string]json.RawMessage
		return json.Unmarshal(raw, &addresses) == nil
	case "clients.config":
		var config map[string]map[string]json.RawMessage
		return json.Unmarshal(raw, &config) == nil
	case "clients.inbounds":
		var inboundIDs []uint
		return json.Unmarshal(raw, &inboundIDs) == nil
	case "clients.links":
		var links []struct {
			Type   string `json:"type"`
			Remark string `json:"remark"`
			URI    string `json:"uri"`
		}
		return json.Unmarshal(raw, &links) == nil
	case "clients.history":
		var history []model.ClientHistoryEntry
		return json.Unmarshal(raw, &history) == nil
	default:
		return true
	}
}

func validBackupJSONSetting(key string, raw []byte) bool {
	switch key {
	case "remoteBackupConfig":
		var value struct {
			Enabled         bool   `json:"enabled"`
			IntervalMinutes int    `json:"intervalMinutes"`
			Retention       int    `json:"retention"`
			Destination     string `json:"destination"`
			Username        string `json:"username"`
			Password        string `json:"password"`
		}
		return json.Unmarshal(raw, &value) == nil
	case "remoteBackupState":
		var value struct {
			LastOperation    string    `json:"lastOperation"`
			LastStartedAt    time.Time `json:"lastStartedAt"`
			LastFinishedAt   time.Time `json:"lastFinishedAt"`
			LastSuccessAt    time.Time `json:"lastSuccessAt"`
			LastArtifact     string    `json:"lastArtifact"`
			NextDueAt        time.Time `json:"nextDueAt"`
			LastError        string    `json:"lastError"`
			RetentionWarning string    `json:"retentionWarning"`
		}
		return json.Unmarshal(raw, &value) == nil
	case "outboundFailover":
		var policies []struct {
			Tag               string   `json:"tag"`
			Members           []string `json:"members"`
			TestURL           string   `json:"testUrl"`
			IntervalSeconds   int      `json:"intervalSeconds"`
			FailureThreshold  int      `json:"failureThreshold"`
			RecoveryThreshold int      `json:"recoveryThreshold"`
			Enabled           bool     `json:"enabled"`
		}
		return json.Unmarshal(raw, &policies) == nil
	default:
		return true
	}
}

func validBackupJSON(raw []byte, kind backupJSONKind) bool {
	trimmed := bytes.TrimSpace(raw)
	if !json.Valid(trimmed) {
		return false
	}
	if bytes.Equal(trimmed, []byte("null")) || kind == backupJSONAny {
		return true
	}
	switch kind {
	case backupJSONObject:
		return len(trimmed) > 0 && trimmed[0] == '{'
	case backupJSONArray:
		return len(trimmed) > 0 && trimmed[0] == '['
	default:
		return true
	}
}

func ImportDB(file multipart.File) error {
	return ImportDBWithMaintenance(file, false)
}

// ImportDBWithMaintenance preserves an existing pause in the replacement
// before the live connection is closed. Only the API captures lifecycle state.
func ImportDBWithMaintenance(file multipart.File, preserveMaintenance bool) error {
	return ImportDBWithMaintenanceAndValidator(file, preserveMaintenance, nil)
}

// ImportDBWithMaintenanceAndValidator validates the generated runtime config
// on the isolated restore copy before touching the live database.
func ImportDBWithMaintenanceAndValidator(file multipart.File, preserveMaintenance bool, validator RestoreSnapshotConfigValidator) error {
	// Check if the file is a SQLite database
	isValidDb, err := IsSQLiteDB(file)
	if err != nil {
		return common.NewErrorf("Error checking db file format: %v", err)
	}
	if !isValidDb {
		return common.NewError("Invalid db file format")
	}

	// Reset the file reader to the beginning
	_, err = file.Seek(0, 0)
	if err != nil {
		return common.NewErrorf("Error resetting file reader: %v", err)
	}

	dbPath := config.GetDBPath()
	tempFile, err := createRestoreTempFile(dbPath)
	if err != nil {
		return common.NewErrorf("Error creating temporary db file: %v", err)
	}
	tempPath := tempFile.Name()
	defer func() {
		_ = tempFile.Close()
		_ = os.Remove(tempPath)
	}()

	// Save uploaded file to temporary file
	written, err := io.Copy(tempFile, io.LimitReader(file, MaxDatabaseBackupSize+1))
	if err != nil {
		return common.NewErrorf("Error saving db: %v", err)
	}
	if written > MaxDatabaseBackupSize {
		return common.NewError("Database backup exceeds 1 GiB limit")
	}
	if err := tempFile.Sync(); err != nil {
		return common.NewErrorf("Error syncing temporary db: %v", err)
	}
	if err := tempFile.Close(); err != nil {
		return common.NewErrorf("Error closing temporary db: %v", err)
	}

	if err := validateAndSanitizeRestoreDB(tempPath); err != nil {
		return common.NewErrorf("备份校验失败: %v", err)
	}
	if _, err := prepareRestorePortConflicts(tempPath); err != nil {
		return common.NewErrorf("备份冲突清理预检失败: %v", err)
	}
	if err := validateRestoreSnapshotConfig(tempPath, validator); err != nil {
		return common.NewErrorf("备份校验失败: %v", err)
	}

	// Check if we can init db or not
	newDb, err := gorm.Open(sqlite.Open(tempPath), &gorm.Config{})
	if err != nil {
		return common.NewErrorf("Error checking db: %v", err)
	}
	newSQLDB, err := newDb.DB()
	if err != nil {
		return common.NewErrorf("Error opening validated db: %v", err)
	}
	if preserveMaintenance {
		if err := preserveRestoreMaintenance(newDb); err != nil {
			_ = newSQLDB.Close()
			return common.NewError("Error preserving maintenance state in replacement db")
		}
	}
	liveDB := GetDB()
	if liveDB == nil {
		_ = newSQLDB.Close()
		return errors.New("database is not initialized")
	}
	if err := AdvanceRestoredAuthSessionEpoch(liveDB, newDb); err != nil {
		_ = newSQLDB.Close()
		return common.NewError("Error advancing restored authentication session epoch")
	}
	if err := newSQLDB.Close(); err != nil {
		return common.NewErrorf("Error closing validated db: %v", err)
	}

	// Flush and close the live DB only after the replacement has passed all validation.
	if err := liveDB.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
		return common.NewErrorf("Error checkpointing current db: %v", err)
	}
	if err := CloseDB(); err != nil {
		reopenErr := InitDB(dbPath)
		return errors.Join(common.NewErrorf("Error closing current db: %v", err), reopenErr)
	}
	removeSQLiteSidecars(dbPath)

	// Backup the current database for fallback
	fallbackPath := fmt.Sprintf("%s.backup", dbPath)
	// Rename replaces an existing fallback atomically on the supported Linux/macOS
	// platforms. Do not delete the only previous recovery point before this succeeds.
	if err := moveCurrentDatabaseToFallback(dbPath); err != nil {
		reopenErr := InitDB(dbPath)
		return errors.Join(common.NewErrorf("Error backing up current db file: %v", err), reopenErr)
	}

	// Move temp to DB path
	err = os.Rename(tempPath, dbPath)
	if err != nil {
		restoreErr := restoreFallbackDatabase(dbPath, fallbackPath)
		return errors.Join(common.NewErrorf("Error moving db file: %v", err), restoreErr)
	}

	err = InitDB(dbPath)
	if err != nil {
		restoreErr := restoreFallbackDatabase(dbPath, fallbackPath)
		return errors.Join(common.NewErrorf("Error opening restored db: %v", err), restoreErr)
	}
	if err := GetDB().Transaction(func(tx *gorm.DB) error {
		return RotateAuthSessionEpoch(tx)
	}); err != nil {
		restoreErr := restoreFallbackDatabase(dbPath, fallbackPath)
		return errors.Join(common.NewError("Error rotating restored authentication session epoch"), restoreErr)
	}

	if err := cleanupRestoredInboundConflicts(); err != nil {
		logger.Warning("cleanup conflicted inbounds after restore failed:", err)
	}
	if err := cleanupRestoredEndpointConflicts(); err != nil {
		logger.Warning("cleanup conflicted endpoints after restore failed:", err)
	}
	logger.Info("database restore completed; fallback database kept at ", fallbackPath)

	// Restart app
	err = requestRestartAfterDatabaseRestore()
	if err != nil {
		return common.NewErrorf("Error restarting app: %v", err)
	}

	return nil
}

func createRestoreTempFile(dbPath string) (*os.File, error) {
	pattern := "." + filepath.Base(dbPath) + ".restore-*"
	return os.CreateTemp(filepath.Dir(dbPath), pattern)
}

func moveCurrentDatabaseToFallback(dbPath string) error {
	fallbackPath := dbPath + ".backup"
	if err := os.Rename(dbPath, fallbackPath); err != nil {
		return err
	}
	removeSQLiteSidecars(fallbackPath)
	return nil
}

func preserveRestoreMaintenance(conn *gorm.DB) error {
	return conn.Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&model.Setting{}).Where("key = ?", "maintenanceMode").Update("value", "true")
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return errors.New("backup settings are incomplete: missing maintenanceMode")
		}
		return nil
	})
}

func removeSQLiteSidecars(path string) {
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			logger.Warning("remove sqlite sidecar failed:", err)
		}
	}
}

func restoreFallbackDatabase(dbPath, fallbackPath string) error {
	_ = CloseDB()
	if err := os.Remove(dbPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return common.NewErrorf("Error removing failed restored db: %v", err)
	}
	removeSQLiteSidecars(dbPath)
	if err := os.Rename(fallbackPath, dbPath); err != nil {
		return common.NewErrorf("Error restoring fallback db: %v", err)
	}
	if err := InitDB(dbPath); err != nil {
		return common.NewErrorf("Error reopening fallback db: %v", err)
	}
	return nil
}

// validateAndSanitizeRestoreDB checks the uploaded database before it can
// replace the live database. This keeps a bad backup from taking the panel
// offline and removes machine-specific TLS paths that cannot work locally.
func validateAndSanitizeRestoreDB(path string) error {
	return validateAndSanitizeRestoreDBWithValidator(path, nil)
}

func validateAndSanitizeRestoreDBWithValidator(path string, validator RestoreSnapshotConfigValidator) error {
	if err := sanitizeAndValidateRestoreDBSnapshot(path); err != nil {
		return err
	}
	return validateRestoreSnapshotConfig(path, validator)
}

func sanitizeAndValidateRestoreDBSnapshot(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), restoreValidationTimeout)
	defer cancel()
	// Import and rehearsal share the same read-only acceptance gate. Only a
	// real restore may subsequently sanitize machine-specific TLS paths.
	if _, err := RehearseDB(ctx, path); err != nil {
		return err
	}
	if _, err := MigrateSupportedRuntimeColumns(path); err != nil {
		return fmt.Errorf("migrate supported runtime columns in restore copy: %w", err)
	}
	if _, err := MigrateOptionalTLSReferences(path); err != nil {
		return fmt.Errorf("migrate optional TLS references in restore copy: %w", err)
	}
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		return err
	}
	sqlDB, err := conn.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()
	if err := CheckForeignKeyIntegrity(ctx, sqlDB); err != nil {
		return err
	}
	conn = conn.WithContext(ctx)
	if err := clearBackupForwardingState(conn); err != nil {
		return err
	}

	var settings []model.Setting
	if err := conn.Where("key IN ?", []string{"webCertFile", "webKeyFile", "webDomain", "subCertFile", "subKeyFile", "subDomain"}).Find(&settings).Error; err != nil {
		return err
	}
	values := make(map[string]string, len(settings))
	for _, setting := range settings {
		values[setting.Key] = setting.Value
	}
	updates := make(map[string]string)
	for _, settings := range []struct{ cert, key, domain string }{
		{cert: "webCertFile", key: "webKeyFile", domain: "webDomain"},
		{cert: "subCertFile", key: "subKeyFile", domain: "subDomain"},
	} {
		cert, key := strings.TrimSpace(values[settings.cert]), strings.TrimSpace(values[settings.key])
		if cert == "" && key == "" {
			continue
		}
		certPEM, certErr := readRestoreTLSFile(cert)
		keyPEM, keyErr := readRestoreTLSFile(key)
		valid := certErr == nil && keyErr == nil
		if valid {
			var certificate tls.Certificate
			certificate, certErr = tls.X509KeyPair(certPEM, keyPEM)
			valid = certErr == nil && len(certificate.Certificate) > 0
			if domain := strings.TrimSpace(values[settings.domain]); valid && domain != "" {
				leaf, err := x509.ParseCertificate(certificate.Certificate[0])
				valid = err == nil && leaf.VerifyHostname(domain) == nil
			}
		}
		if !valid {
			updates[settings.cert], updates[settings.key], updates[settings.domain] = "", "", ""
		}
	}
	if len(updates) > 0 {
		if err := conn.Transaction(func(tx *gorm.DB) error {
			for key, value := range updates {
				result := tx.Model(&model.Setting{}).Where("key = ?", key).Update("value", value)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected == 0 {
					return fmt.Errorf("backup settings are incomplete: missing %s", key)
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func validateRestoreSnapshotConfig(path string, validator RestoreSnapshotConfigValidator) error {
	if validator == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), restoreValidationTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validator(ctx, path); err != nil {
		return fmt.Errorf("generated sing-box config validation failed: %w", err)
	}
	return nil
}

func prepareRestorePortConflicts(path string) (restoreConflictReview, error) {
	review := restoreConflictReview{Conflicts: []restorePortConflict{}}
	sshPorts, err := detectSSHListenPortsForRestore()
	if err != nil {
		review.CheckNote = "无法检测本机 SSH 监听端口，预览未能检查端口冲突。"
		return review, nil
	}

	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		return review, err
	}
	sqlDB, err := conn.DB()
	if err != nil {
		return review, err
	}
	review.Conflicts, err = cleanupRestorePortConflictsInDB(conn, sshPorts)
	closeErr := sqlDB.Close()
	if err != nil {
		return review, err
	}
	if closeErr != nil {
		return review, closeErr
	}
	review.Checked = true
	return review, nil
}
func readRestoreTLSFile(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxRestoreTLSFileSize {
		return nil, fmt.Errorf("TLS file has unsupported type or size")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxRestoreTLSFileSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxRestoreTLSFileSize {
		return nil, fmt.Errorf("TLS file exceeds size limit")
	}
	return data, nil
}

// ValidateDB copies and validates a backup without touching the live database.
// It is used by the restore preview so the user can inspect the backup first.
func ValidateDB(file multipart.File) (map[string]interface{}, error) {
	return ValidateDBWithConfigValidator(file, nil)
}

// ValidateDBWithConfigValidator includes generated sing-box configuration in
// the preview acceptance gate without mutating the live database.
func ValidateDBWithConfigValidator(file multipart.File, validator RestoreSnapshotConfigValidator) (map[string]interface{}, error) {
	if valid, err := IsSQLiteDB(file); err != nil {
		return nil, common.NewErrorf("Error checking db file format: %v", err)
	} else if !valid {
		return nil, common.NewError("Invalid db file format")
	}
	if _, err := file.Seek(0, 0); err != nil {
		return nil, common.NewErrorf("Error resetting file reader: %v", err)
	}
	tempFile, err := os.CreateTemp(filepath.Dir(config.GetDBPath()), ".novas-restore-validate-*.db")
	if err != nil {
		return nil, err
	}
	tempPath := tempFile.Name()
	defer os.Remove(tempPath)
	written, err := io.Copy(tempFile, io.LimitReader(file, MaxDatabaseBackupSize+1))
	if err != nil {
		_ = tempFile.Close()
		return nil, err
	}
	if written > MaxDatabaseBackupSize {
		_ = tempFile.Close()
		return nil, common.NewError("Database backup exceeds 1 GiB limit")
	}
	if err := tempFile.Sync(); err != nil {
		_ = tempFile.Close()
		return nil, err
	}
	if err := tempFile.Close(); err != nil {
		return nil, err
	}
	if err := validateAndSanitizeRestoreDB(tempPath); err != nil {
		return nil, common.NewErrorf("备份校验失败: %v", err)
	}
	conflictReview, err := prepareRestorePortConflicts(tempPath)
	if err != nil {
		return nil, common.NewErrorf("备份冲突清理预检失败: %v", err)
	}
	if err := validateRestoreSnapshotConfig(tempPath, validator); err != nil {
		return nil, common.NewErrorf("备份校验失败: %v", err)
	}

	conn, err := gorm.Open(sqlite.Open(tempPath), &gorm.Config{})
	if err != nil {
		return nil, err
	}
	sqlDB, err := conn.DB()
	if err != nil {
		return nil, err
	}
	defer sqlDB.Close()
	report := map[string]interface{}{"valid": true}
	report["ssh_conflict_check"] = conflictReview.Checked
	report["restore_conflicts"] = conflictReview.Conflicts
	if conflictReview.CheckNote != "" {
		report["ssh_conflict_check_error"] = conflictReview.CheckNote
	}
	for _, table := range []string{"settings", "tls", "inbounds", "outbounds", "endpoints", "managed_port_entries", "services", "users", "tokens", "clients", "stats", "traffic_budget_samples", "changes"} {
		var count int64
		if err := conn.Table(table).Count(&count).Error; err != nil {
			continue
		}
		report[table] = count
	}
	var fleetSetting model.Setting
	if err := conn.Where("key = ?", "fleetServers").First(&fleetSetting).Error; err == nil {
		var fleet []interface{}
		if json.Unmarshal([]byte(fleetSetting.Value), &fleet) == nil {
			report["fleet_servers"] = len(fleet)
		}
	}
	return report, nil
}

func IsSQLiteDB(file io.Reader) (bool, error) {
	signature := []byte("SQLite format 3\x00")
	buf := make([]byte, len(signature))
	if _, err := io.ReadFull(file, buf); err != nil {
		return false, err
	}
	return bytes.Equal(buf, signature), nil
}

func SendSighup() error {
	// Get the current process
	process, err := os.FindProcess(os.Getpid())
	if err != nil {
		return err
	}

	// Send SIGHUP to the current process
	go func() {
		time.Sleep(3 * time.Second)
		if signalErr := process.Signal(syscall.SIGHUP); signalErr != nil {
			logger.Error("send signal SIGHUP failed:", signalErr)
		}
	}()
	return nil
}
