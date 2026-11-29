package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/CatMsg/NovaPanel/config"
	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/service"
)

func TestUpdateSettingRecoversLegacyInvalidRoutePrefixes(t *testing.T) {
	dbFolder := t.TempDir()
	t.Setenv("NOVAS_DB_FOLDER", dbFolder)
	t.Cleanup(func() { _ = database.CloseDB() })

	if err := database.InitDB(config.GetDBPath()); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	if err := database.GetDB().Table("settings").Where("key = ?", "webPath").Update("value", "/panel/*rest/").Error; err != nil {
		t.Fatalf("seed legacy invalid webPath: %v", err)
	}
	if err := database.GetDB().Table("settings").Where("key = ?", "subPath").Update("value", "/sub/:id/").Error; err != nil {
		t.Fatalf("seed legacy invalid subPath: %v", err)
	}
	if err := database.CloseDB(); err != nil {
		t.Fatalf("close database before offline recovery: %v", err)
	}

	if err := updateSetting(0, "/panel-v2/", 0, "/subscriptions/v2/", "", "", "", "", "", "", false, false); err != nil {
		t.Fatalf("recover route prefixes with setting command: %v", err)
	}

	settings := &service.SettingService{}
	if path, err := settings.GetWebPath(); err != nil || path != "/panel-v2/" {
		t.Fatalf("recovered webPath = %q, %v; want /panel-v2/", path, err)
	}
	if path, err := settings.GetSubPath(); err != nil || path != "/subscriptions/v2/" {
		t.Fatalf("recovered subPath = %q, %v; want /subscriptions/v2/", path, err)
	}
}

func TestUpdateSettingStoresDomainsAndTLSPaths(t *testing.T) {
	dbFolder := t.TempDir()
	t.Setenv("NOVAS_DB_FOLDER", dbFolder)
	t.Cleanup(func() { _ = database.CloseDB() })

	if err := database.InitDB(config.GetDBPath()); err != nil {
		t.Fatalf("initialize database: %v", err)
	}

	certFile := filepath.Join(t.TempDir(), "fullchain.pem")
	keyFile := filepath.Join(t.TempDir(), "privkey.pem")
	if err := os.WriteFile(certFile, []byte("certificate"), 0o600); err != nil {
		t.Fatalf("write certificate fixture: %v", err)
	}
	if err := os.WriteFile(keyFile, []byte("private key"), 0o600); err != nil {
		t.Fatalf("write key fixture: %v", err)
	}

	if err := updateSetting(0, "", 0, "", "panel.example.com", "panel.example.com", certFile, keyFile, certFile, keyFile, false, false); err != nil {
		t.Fatalf("store domains and TLS paths: %v", err)
	}

	settings := &service.SettingService{}
	for name, check := range map[string]struct {
		get  func() (string, error)
		want string
	}{
		"panel domain":        {settings.GetWebDomain, "panel.example.com"},
		"subscription domain": {settings.GetSubDomain, "panel.example.com"},
		"panel certificate":   {settings.GetCertFile, certFile},
		"panel key":           {settings.GetKeyFile, keyFile},
		"subscription cert":   {settings.GetSubCertFile, certFile},
		"subscription key":    {settings.GetSubKeyFile, keyFile},
	} {
		got, err := check.get()
		if err != nil {
			t.Errorf("get %s: %v", name, err)
			continue
		}
		if got != check.want {
			t.Errorf("%s = %q, want %q", name, got, check.want)
		}
	}
}
