package database

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/CatMsg/NovaPanel/database/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestValidateDBPreviewMatchesSSHConflictCleanup(t *testing.T) {
	t.Setenv("NOVAS_DB_FOLDER", t.TempDir())
	binDir := t.TempDir()
	sshd := filepath.Join(binDir, "sshd")
	if err := os.WriteFile(sshd, []byte("#!/bin/sh\nprintf 'port 22\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	backupPath := restoreReviewSnapshot(t, "[]")
	backupDB, err := gorm.Open(sqlite.Open(backupPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	badInbound := model.Inbound{
		Type:    "vless",
		Tag:     "preview-ssh-conflict",
		Options: json.RawMessage(`{"listen_port":22}`),
	}
	goodInbound := model.Inbound{
		Type:    "vless",
		Tag:     "preview-safe",
		Options: json.RawMessage(`{"listen_port":8080}`),
	}
	if err := backupDB.Create(&badInbound).Error; err != nil {
		t.Fatal(err)
	}
	if err := backupDB.Create(&goodInbound).Error; err != nil {
		t.Fatal(err)
	}
	badEndpoint := model.Endpoint{
		Type:    "wireguard",
		Tag:     "preview-conflicted-endpoint",
		Options: json.RawMessage(`{"listen_port":22}`),
	}
	if err := backupDB.Create(&badEndpoint).Error; err != nil {
		t.Fatal(err)
	}
	client := model.Client{
		Enable:   true,
		Name:     "preview-client",
		Inbounds: json.RawMessage(`[1,2]`),
		Links:    json.RawMessage(`[{"remark":"preview-ssh-conflict"},{"remark":"preview-safe"}]`),
	}
	if err := backupDB.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	for _, entry := range []model.ManagedPortEntry{
		{Scope: "inbound", OwnerId: badInbound.Id, OwnerTag: badInbound.Tag, Port: 22},
		{Scope: "inbound", OwnerId: goodInbound.Id, OwnerTag: goodInbound.Tag, Port: 8080},
		{Scope: "endpoint", OwnerId: badEndpoint.Id, OwnerTag: badEndpoint.Tag, Port: 22},
	} {
		if err := backupDB.Create(&entry).Error; err != nil {
			t.Fatal(err)
		}
	}
	backupSQL, err := backupDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := backupSQL.Close(); err != nil {
		t.Fatal(err)
	}

	file, err := os.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	validatorCalled := false
	validator := func(_ context.Context, snapshot string) error {
		validatorCalled = true
		snapshotDB, err := gorm.Open(sqlite.Open(snapshot), &gorm.Config{})
		if err != nil {
			return err
		}
		var count int64
		if err := snapshotDB.Model(&model.Inbound{}).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			return errUnexpectedPreviewInboundCount(count)
		}
		return nil
	}
	report, err := ValidateDBWithConfigValidator(file, validator)
	if err != nil {
		t.Fatalf("validate backup: %v", err)
	}
	if !validatorCalled {
		t.Fatal("generated config validator was not called")
	}
	if report["ssh_conflict_check"] != true {
		t.Fatalf("SSH conflict check = %v, want true", report["ssh_conflict_check"])
	}
	if report["inbounds"] != int64(1) || report["endpoints"] != int64(0) {
		t.Fatalf("preview counts do not reflect conflict cleanup: inbounds=%v endpoints=%v", report["inbounds"], report["endpoints"])
	}
	if report["managed_port_entries"] != int64(1) {
		t.Fatalf("remaining managed port entries = %v, want only the safe inbound rule", report["managed_port_entries"])
	}
	conflicts, ok := report["restore_conflicts"].([]restorePortConflict)
	if !ok || len(conflicts) != 2 {
		t.Fatalf("preview conflicts = %#v, want inbound and endpoint conflict records", report["restore_conflicts"])
	}
	if conflicts[0].Resource != "inbound" || conflicts[0].Tag != badInbound.Tag || len(conflicts[0].Ports) != 1 || conflicts[0].Ports[0] != 22 {
		t.Fatalf("inbound conflict preview = %#v", conflicts[0])
	}
	if conflicts[1].Resource != "endpoint" || conflicts[1].Tag != badEndpoint.Tag || len(conflicts[1].Ports) != 1 || conflicts[1].Ports[0] != 22 {
		t.Fatalf("endpoint conflict preview = %#v", conflicts[1])
	}
}

func TestValidateDBMigratesLegacyManualDisableStateOnCopy(t *testing.T) {
	t.Setenv("NOVAS_DB_FOLDER", t.TempDir())
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "sshd"), []byte("#!/bin/sh\nprintf 'port 22\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	backupPath := restoreReviewSnapshot(t, "[]")
	backupDB, err := gorm.Open(sqlite.Open(backupPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	client := model.Client{
		Enable: false, Name: "legacy-disabled-monthly", AutoReset: true,
		Config: json.RawMessage(`{}`), Inbounds: json.RawMessage(`[]`), Links: json.RawMessage(`[]`),
	}
	if err := backupDB.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	if err := backupDB.Exec("ALTER TABLE clients DROP COLUMN manual_disabled").Error; err != nil {
		t.Fatal(err)
	}
	backupSQL, err := backupDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := backupSQL.Close(); err != nil {
		t.Fatal(err)
	}

	file, err := os.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	validator := func(_ context.Context, snapshot string) error {
		snapshotDB, err := gorm.Open(sqlite.Open(snapshot), &gorm.Config{})
		if err != nil {
			return err
		}
		var restored model.Client
		if err := snapshotDB.Where("name = ?", client.Name).First(&restored).Error; err != nil {
			return err
		}
		if !restored.ManualDisabled {
			return fmt.Errorf("legacy disabled client was not marked as manually disabled")
		}
		return nil
	}
	if _, err := ValidateDBWithConfigValidator(file, validator); err != nil {
		t.Fatalf("validate and migrate legacy backup copy: %v", err)
	}
	if backupDB, err := gorm.Open(sqlite.Open(backupPath), &gorm.Config{}); err != nil {
		t.Fatal(err)
	} else {
		if backupDB.Migrator().HasColumn(&model.Client{}, "manual_disabled") {
			t.Fatal("validation migrated the uploaded source file instead of its temporary copy")
		}
		backupSQL, err := backupDB.DB()
		if err != nil {
			t.Fatal(err)
		}
		_ = backupSQL.Close()
	}
}

func errUnexpectedPreviewInboundCount(count int64) error {
	return fmt.Errorf("generated config validator saw %d inbounds after conflict cleanup, want 1", count)
}
