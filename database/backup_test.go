package database

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type oneByteReader struct{ reader io.Reader }

func (r oneByteReader) Read(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	return r.reader.Read(p)
}

func TestIsSQLiteDBHandlesShortReads(t *testing.T) {
	valid := oneByteReader{reader: bytes.NewReader([]byte("SQLite format 3\x00"))}
	got, err := IsSQLiteDB(valid)
	if err != nil || !got {
		t.Fatalf("fragmented SQLite signature = %t, err=%v; want true", got, err)
	}

	truncated := oneByteReader{reader: bytes.NewReader([]byte("SQLite"))}
	got, err = IsSQLiteDB(truncated)
	if got || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated SQLite signature = %t, err=%v; want unexpected EOF", got, err)
	}
}

func TestBackupStripsRemoteSecretsAndRehearsalIsReadOnly(t *testing.T) {
	if err := InitDB(filepath.Join(t.TempDir(), "snapshot-source.db")); err != nil {
		t.Fatal(err)
	}
	settings := map[string]string{}
	for _, key := range CurrentRequiredSettingKeys() {
		settings[key] = ""
	}
	settings["secret"] = "restore-test-signing-secret-32-bytes"
	settings["timeLocation"] = "UTC"
	settings["webPort"] = "2095"
	settings["subPort"] = "2096"
	settings["webPath"] = "/app/"
	settings["subPath"] = "/sub/"
	settings["config"] = `{"log":{"level":"info"}}`
	settings["maintenanceMode"] = "false"
	settings["sessionMaxAge"] = "0"
	settings["subUpdates"] = "12"
	for key, value := range map[string]string{
		"remoteBackupConfig": `{"password":"synthetic-never-export"}`, "remoteBackupOwner": "synthetic-owner", "remoteBackupState": "synthetic-state",
		"webCertFile": "", "webKeyFile": "", "webDomain": "", "subCertFile": "", "subKeyFile": "", "subDomain": "", "test-marker": "preserve",
	} {
		settings[key] = value
	}
	for key, value := range settings {
		if err := GetDB().Create(&model.Setting{Key: key, Value: value}).Error; err != nil {
			t.Fatal(err)
		}
	}
	journal := model.ManagedForwardPlanState{Id: 1, HostId: "synthetic-host-digest", PlanJSON: []byte(`{"entries":[{"tag":"synthetic-private-rule"}]}`)}
	if err := GetDB().Create(&journal).Error; err != nil {
		t.Fatal(err)
	}
	path, cleanup, err := CreateDBBackup("")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	info, err := os.Stat(filepath.Dir(path))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatal("snapshot directory not private")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(before, []byte("synthetic-never-export")) || bytes.Contains(before, []byte("synthetic-owner")) {
		t.Fatal("snapshot contains removed secret or ownership bytes")
	}
	if bytes.Contains(before, []byte(journal.HostId)) || bytes.Contains(before, []byte("synthetic-private-rule")) {
		t.Fatal("snapshot retained host-specific firewall recovery data")
	}
	var live model.ManagedForwardPlanState
	if err := GetDB().First(&live, journal.Id).Error; err != nil || live.HostId != journal.HostId || !bytes.Equal(live.PlanJSON, journal.PlanJSON) {
		t.Fatalf("export changed the live firewall recovery journal: %v", err)
	}
	backupDB, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var backupSettings []model.Setting
	if err := backupDB.Where("key LIKE ?", "remoteBackup%").Find(&backupSettings).Error; err != nil {
		t.Fatal(err)
	}
	backupSQL, _ := backupDB.DB()
	_ = backupSQL.Close()
	if len(backupSettings) != 3 {
		t.Fatalf("snapshot contains %d remote backup setting keys, want 3", len(backupSettings))
	}
	for _, setting := range backupSettings {
		if setting.Value != "" {
			t.Fatalf("snapshot retained sensitive setting %s", setting.Key)
		}
	}
	counts, err := RehearseDB(context.Background(), path)
	if err != nil || counts["users"] != 1 {
		t.Fatalf("rehearsal: %v %v", counts, err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("rehearsal changed snapshot bytes")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
			t.Fatal("rehearsal created sidecar")
		}
	}
	var value model.Setting
	if err := GetDB().Where("key = ?", "remoteBackupConfig").First(&value).Error; err != nil || !stringsContainsSynthetic(value.Value) {
		t.Fatal("snapshot removed live credential")
	}
}

func stringsContainsSynthetic(value string) bool {
	return bytes.Contains([]byte(value), []byte("synthetic-never-export"))
}

func TestPreserveRestoreMaintenanceBeforeSwap(t *testing.T) {
	for _, value := range []string{"false", "true"} {
		path := filepath.Join(t.TempDir(), "replacement.db")
		conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Migrator().CreateTable(&model.Setting{}); err != nil {
			t.Fatal(err)
		}
		if err := conn.Create(&model.Setting{Key: "maintenanceMode", Value: value}).Error; err != nil {
			t.Fatal(err)
		}
		if err := preserveRestoreMaintenance(conn); err != nil {
			t.Fatal(err)
		}
		var rows []model.Setting
		if err := conn.Where("key = ?", "maintenanceMode").Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].Value != "true" {
			t.Fatal("replacement pause not preserved")
		}
		sqlDB, _ := conn.DB()
		_ = sqlDB.Close()
	}
	path := filepath.Join(t.TempDir(), "missing-maintenance.db")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Migrator().CreateTable(&model.Setting{}); err != nil {
		t.Fatal(err)
	}
	if err := preserveRestoreMaintenance(conn); err == nil || !strings.Contains(err.Error(), "missing maintenanceMode") {
		t.Fatalf("missing current setting should fail rather than be created, got %v", err)
	}
	sqlDB, _ := conn.DB()
	_ = sqlDB.Close()
}

func TestImportDBAdvancesAuthSessionEpochFromLiveDatabase(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NOVAS_DB_FOLDER", dir)
	if err := InitDB(config.GetDBPath()); err != nil {
		t.Fatalf("initialize live database: %v", err)
	}
	if err := GetDB().Create(&model.Setting{Key: AuthSessionEpochSettingKey, Value: "7"}).Error; err != nil {
		t.Fatalf("set live auth session epoch: %v", err)
	}
	if err := RevokeSession(GetDB(), "id:live-revoked"); err != nil {
		t.Fatalf("revoke live session: %v", err)
	}

	backupPath := filepath.Join(t.TempDir(), "legacy-backup.db")
	backupDB, err := gorm.Open(sqlite.Open(backupPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	createCompleteTestSchema(t, backupDB)
	settings := restoreReviewSettings("[]")
	if err := backupDB.Create(&settings).Error; err != nil {
		t.Fatalf("prepare legacy backup: %v", err)
	}
	if err := RevokeSession(backupDB, "id:backup-revoked"); err != nil {
		t.Fatalf("prepare backup revocation: %v", err)
	}
	backupSQL, err := backupDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := backupSQL.Close(); err != nil {
		t.Fatal(err)
	}

	backupFile, err := os.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer backupFile.Close()
	previousRestart := requestRestartAfterDatabaseRestore
	requestRestartAfterDatabaseRestore = func() error { return nil }
	t.Cleanup(func() { requestRestartAfterDatabaseRestore = previousRestart })

	if err := ImportDBWithMaintenance(backupFile, false); err != nil {
		t.Fatalf("import legacy backup: %v", err)
	}
	if epoch, err := GetAuthSessionEpoch(GetDB()); err != nil || epoch != 9 {
		t.Fatalf("restored auth session epoch = %d, err=%v; want 9", epoch, err)
	}
	for _, identity := range []string{"id:live-revoked", "id:backup-revoked"} {
		epoch, revoked, err := ReadSessionState(GetDB(), identity)
		if err != nil || epoch != 9 || revoked {
			t.Fatalf("restored state for %s: epoch=%d revoked=%v err=%v", identity, epoch, revoked, err)
		}
	}
}

func TestImportDBRejectsSnapshotConfigBeforeLiveSwap(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NOVAS_DB_FOLDER", dir)
	if err := InitDB(config.GetDBPath()); err != nil {
		t.Fatalf("initialize live database: %v", err)
	}
	if err := GetDB().Create(&model.Setting{Key: "restore-marker", Value: "keep-live"}).Error; err != nil {
		t.Fatal(err)
	}

	backupPath := restoreReviewSnapshot(t, "[]")
	backupFile, err := os.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer backupFile.Close()
	called := false
	validator := func(_ context.Context, snapshot string) error {
		called = true
		if snapshot == config.GetDBPath() {
			t.Fatal("validator received live database path instead of isolated restore copy")
		}
		return errors.New("synthetic sing-box parse failure")
	}
	if err := ImportDBWithMaintenanceAndValidator(backupFile, false, validator); err == nil || !strings.Contains(err.Error(), "synthetic sing-box parse failure") {
		t.Fatalf("restore should reject invalid generated config: %v", err)
	}
	if !called {
		t.Fatal("restore config validator was not called")
	}
	var marker model.Setting
	if err := GetDB().Where("key = ?", "restore-marker").First(&marker).Error; err != nil || marker.Value != "keep-live" {
		t.Fatalf("failed restore changed live database marker: marker=%+v err=%v", marker, err)
	}
}

func TestImportDBUsesPrivateRandomTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "novas.db")
	tempFile, err := createRestoreTempFile(dbPath)
	if err != nil {
		t.Fatalf("create restore temp file: %v", err)
	}
	info, err := tempFile.Stat()
	if err != nil {
		t.Fatalf("stat restore temp file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("restore temp permissions = %o, want 600", info.Mode().Perm())
	}
	if filepath.Dir(tempFile.Name()) != dir || tempFile.Name() == dbPath+".temp" {
		t.Fatalf("restore temp path = %q, want unique file beside live DB", tempFile.Name())
	}
	if err := tempFile.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(tempFile.Name()); err != nil {
		t.Fatalf("remove permission-test temp file: %v", err)
	}

	t.Setenv("NOVAS_DB_FOLDER", dir)
	if err := InitDB(config.GetDBPath()); err != nil {
		t.Fatalf("initialize live database: %v", err)
	}
	legacyTempPath := dbPath + ".temp"
	victimPath := filepath.Join(t.TempDir(), "victim")
	if err := os.Symlink(victimPath, legacyTempPath); err != nil {
		t.Fatalf("plant legacy dangling symlink: %v", err)
	}
	uploadPath := filepath.Join(t.TempDir(), "invalid-upload.db")
	if err := os.WriteFile(uploadPath, []byte("SQLite format 3\x00"), 0o600); err != nil {
		t.Fatalf("write invalid SQLite upload: %v", err)
	}
	upload, err := os.Open(uploadPath)
	if err != nil {
		t.Fatalf("open invalid SQLite upload: %v", err)
	}
	if err := ImportDBWithMaintenance(upload, false); err == nil {
		t.Fatal("invalid backup unexpectedly imported")
	}
	if err := upload.Close(); err != nil {
		t.Fatalf("close upload: %v", err)
	}
	if _, err := os.Lstat(legacyTempPath); err != nil {
		t.Fatalf("legacy path should remain untouched: %v", err)
	}
	if _, err := os.Lstat(victimPath); !os.IsNotExist(err) {
		t.Fatalf("dangling symlink target was created: err=%v", err)
	}
	restoreTemps, err := filepath.Glob(filepath.Join(dir, ".novas.db.restore-*"))
	if err != nil {
		t.Fatalf("find leftover restore temp files: %v", err)
	}
	if len(restoreTemps) != 0 {
		t.Fatalf("failed import left restore temp files: %v", restoreTemps)
	}
}

func TestValidateAndSanitizeRestoreDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restore.db")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	createCompleteTestSchema(t, conn)
	if err := conn.Migrator().CreateTable(&model.ManagedForwardPlanState{}); err != nil {
		t.Fatalf("create host-specific recovery table: %v", err)
	}
	if err := conn.Create(&model.ManagedForwardPlanState{Id: 1, HostId: "foreign-host", PlanJSON: []byte(`{"entries":[]}`), UpdatedAt: 1}).Error; err != nil {
		t.Fatalf("create host-specific recovery state: %v", err)
	}
	fleet := `[{"id":"tk","name":"tk"}]`
	settings := restoreReviewSettings(fleet)
	for index := range settings {
		switch settings[index].Key {
		case "webCertFile":
			settings[index].Value = "/missing/web.crt"
		case "webKeyFile":
			settings[index].Value = "/missing/web.key"
		case "webDomain":
			settings[index].Value = "example.com"
		case "subCertFile":
			settings[index].Value = "/missing/sub.crt"
		case "subKeyFile":
			settings[index].Value = "/missing/sub.key"
		case "subDomain":
			settings[index].Value = "sub.example.com"
		}
	}
	if err := conn.Create(&settings).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := conn.DB()
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}

	if err := validateAndSanitizeRestoreDB(path); err != nil {
		t.Fatalf("validate restore db: %v", err)
	}
	check, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var got []model.Setting
	if err := check.Find(&got).Error; err != nil {
		t.Fatal(err)
	}
	values := make(map[string]string, len(got))
	for _, setting := range got {
		values[setting.Key] = setting.Value
	}
	for _, key := range []string{"webCertFile", "webKeyFile", "webDomain", "subCertFile", "subKeyFile", "subDomain"} {
		if values[key] != "" {
			t.Fatalf("expected restored setting %s to be cleared, got %q", key, values[key])
		}
	}
	if values["fleetServers"] == "" {
		t.Fatal("fleetServers was not preserved")
	}
	var recoveryStateCount int64
	if err := check.Model(&model.ManagedForwardPlanState{}).Count(&recoveryStateCount).Error; err != nil {
		t.Fatalf("count restored host-specific recovery state: %v", err)
	}
	if recoveryStateCount != 0 {
		t.Fatalf("backup restore retained %d host-specific firewall recovery records", recoveryStateCount)
	}
}

func TestRestoreFallbackDatabaseReopensLiveConnection(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "live.db")
	fallbackPath := dbPath + ".backup"
	if err := InitDB(dbPath); err != nil {
		t.Fatal(err)
	}
	if err := GetDB().Create(&model.Setting{Key: "restore-marker", Value: "fallback"}).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, err := GetDB().DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dbPath, fallbackPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, []byte("failed replacement"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := restoreFallbackDatabase(dbPath, fallbackPath); err != nil {
		t.Fatalf("restore fallback: %v", err)
	}
	var setting model.Setting
	if err := GetDB().Where("key = ?", "restore-marker").First(&setting).Error; err != nil {
		t.Fatalf("query reopened fallback: %v", err)
	}
	if setting.Value != "fallback" {
		t.Fatalf("marker = %q, want fallback", setting.Value)
	}
}

func TestMoveCurrentDatabaseToFallbackPreservesExistingBackupOnFailure(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "missing.db")
	fallbackPath := dbPath + ".backup"
	previousBackup := []byte("previous known-good backup")
	if err := os.WriteFile(fallbackPath, previousBackup, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := moveCurrentDatabaseToFallback(dbPath); err == nil {
		t.Fatal("move without a current database unexpectedly succeeded")
	}
	got, err := os.ReadFile(fallbackPath)
	if err != nil {
		t.Fatalf("read previous fallback after failed move: %v", err)
	}
	if !bytes.Equal(got, previousBackup) {
		t.Fatalf("previous fallback changed after failed move: %q", got)
	}
}

func TestMoveCurrentDatabaseToFallbackAtomicallyReplacesExistingBackup(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "current.db")
	fallbackPath := dbPath + ".backup"
	currentDatabase := []byte("current database")
	if err := os.WriteFile(dbPath, currentDatabase, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fallbackPath, []byte("older backup"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := moveCurrentDatabaseToFallback(dbPath); err != nil {
		t.Fatalf("move current database to fallback: %v", err)
	}
	got, err := os.ReadFile(fallbackPath)
	if err != nil {
		t.Fatalf("read replacement fallback: %v", err)
	}
	if !bytes.Equal(got, currentDatabase) {
		t.Fatalf("fallback = %q, want current database %q", got, currentDatabase)
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("current database path still exists after move: %v", err)
	}
}

func TestCreateDBBackupStreamsSnapshotAndAppliesExclusions(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "source.db")
	if err := InitDB(dbPath); err != nil {
		t.Fatal(err)
	}
	if err := GetDB().Create(&model.Stats{DateTime: 1, Resource: "user", Tag: "alice", Traffic: 10}).Error; err != nil {
		t.Fatal(err)
	}
	if err := GetDB().Create(&model.TrafficBudgetSample{DateTime: 1, PeriodStart: 1, UsedBytes: 10}).Error; err != nil {
		t.Fatal(err)
	}
	if err := GetDB().Create(&model.Changes{DateTime: 1, Actor: "test", Key: "clients", Action: "add", Obj: []byte(`{}`)}).Error; err != nil {
		t.Fatal(err)
	}

	backupPath, cleanup, err := CreateDBBackup("stats,changes")
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}
	defer cleanup()
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("backup permissions = %o, want 600", info.Mode().Perm())
	}

	backup, err := gorm.Open(sqlite.Open(backupPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]interface{}{
		"stats": &model.Stats{}, "traffic_budget_samples": &model.TrafficBudgetSample{}, "changes": &model.Changes{},
	} {
		var count int64
		if err := backup.Model(value).Count(&count).Error; err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if count != 0 {
			t.Fatalf("backup contains %d %s rows, want 0", count, name)
		}
	}
}

func TestValidateAndSanitizeRestoreDBRejectsInvalidFleetConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid-fleet.db")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	createCompleteTestSchema(t, conn)
	if err := conn.Create(&model.Setting{Key: "fleetServers", Value: "not-json"}).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := conn.DB()
	_ = sqlDB.Close()
	if err := validateAndSanitizeRestoreDB(path); err == nil {
		t.Fatal("expected invalid fleet config to be rejected")
	}
}
