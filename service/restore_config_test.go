package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CatMsg/NovaPanel/core"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
)

func TestValidateRestoreSnapshotConfigParsesGeneratedSnapshot(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "restore-config.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := (&SettingService{}).GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	previousCore := corePtr
	NewConfigService(core.NewCore())
	t.Cleanup(func() { corePtr = previousCore })

	db := database.GetDB()
	if err := db.Model(&model.Setting{}).Where("key = ?", "config").Update("value", `{"route":{"final":"direct"}}`).Error; err != nil {
		t.Fatal(err)
	}
	var directCount int64
	if err := db.Model(&model.Outbound{}).Where("tag = ?", "direct").Count(&directCount).Error; err != nil {
		t.Fatal(err)
	}
	if directCount == 0 {
		if err := db.Create(&model.Outbound{Type: "direct", Tag: "direct", Options: json.RawMessage(`{}`)}).Error; err != nil {
			t.Fatal(err)
		}
	}

	path, cleanup, err := database.CreateDBBackup("")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if err := ValidateRestoreSnapshotConfig(context.Background(), path); err != nil {
		t.Fatalf("valid generated snapshot config rejected: %v", err)
	}

	badInbound := model.Inbound{
		Type:    "not-a-sing-box-inbound",
		Tag:     "invalid-inbound",
		Options: json.RawMessage(`{"listen":"::","listen_port":12345}`),
	}
	if err := db.Create(&badInbound).Error; err != nil {
		t.Fatal(err)
	}
	badPath, cleanupBad, err := database.CreateDBBackup("")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupBad()
	if err := ValidateRestoreSnapshotConfig(context.Background(), badPath); err == nil || !strings.Contains(err.Error(), "配置结构无效") {
		t.Fatalf("snapshot with unsupported inbound should fail sing-box parsing, got %v", err)
	}
}
