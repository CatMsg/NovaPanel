package cmd

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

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
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate certificate key: %v", err)
	}
	now := time.Now()
	certificate := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "panel.example.com"},
		DNSNames:     []string{"panel.example.com"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, certificate, certificate, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), 0o600); err != nil {
		t.Fatalf("write certificate fixture: %v", err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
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

func TestUpdateSettingRejectsInvalidInputsBeforeMutatingSettings(t *testing.T) {
	for _, test := range []struct {
		name        string
		subPath     string
		webCertFile string
	}{
		{name: "invalid later route path", subPath: "/sub/:id/"},
		{name: "missing later certificate", webCertFile: filepath.Join(t.TempDir(), "missing.pem")},
	} {
		t.Run(test.name, func(t *testing.T) {
			dbFolder := t.TempDir()
			t.Setenv("NOVAS_DB_FOLDER", dbFolder)
			t.Cleanup(func() { _ = database.CloseDB() })
			if err := database.InitDB(config.GetDBPath()); err != nil {
				t.Fatalf("initialize database: %v", err)
			}
			settings := &service.SettingService{}
			before, err := settings.GetWebPath()
			if err != nil {
				t.Fatalf("read panel path before update: %v", err)
			}

			err = updateSetting(0, "/panel-v2/", 0, test.subPath, "", "", test.webCertFile, "", "", "", false, false)
			if err == nil {
				t.Fatal("expected invalid setting input to be rejected")
			}
			after, readErr := settings.GetWebPath()
			if readErr != nil {
				t.Fatalf("read panel path after rejected update: %v", readErr)
			}
			if after != before {
				t.Fatalf("panel path changed to %q after rejected update; want unchanged %q", after, before)
			}
		})
	}
}

func TestUpdateSettingRollsBackAllValuesWhenDatabaseWriteFails(t *testing.T) {
	dbFolder := t.TempDir()
	t.Setenv("NOVAS_DB_FOLDER", dbFolder)
	t.Cleanup(func() { _ = database.CloseDB() })
	if err := database.InitDB(config.GetDBPath()); err != nil {
		t.Fatal(err)
	}
	settings := &service.SettingService{}
	oldWebPath, err := settings.GetWebPath()
	if err != nil {
		t.Fatal(err)
	}
	oldSubPath, err := settings.GetSubPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Exec(`
CREATE TRIGGER reject_sub_path_update
BEFORE UPDATE OF value ON settings
WHEN OLD.key = 'subPath'
BEGIN
  SELECT RAISE(ABORT, 'injected settings write failure');
END;`).Error; err != nil {
		t.Fatal(err)
	}
	if err := updateSetting(0, "/panel-v2/", 0, "/subscriptions-v2/", "", "", "", "", "", "", false, false); err == nil {
		t.Fatal("expected injected database write failure")
	}
	gotWebPath, err := settings.GetWebPath()
	if err != nil {
		t.Fatal(err)
	}
	gotSubPath, err := settings.GetSubPath()
	if err != nil {
		t.Fatal(err)
	}
	if gotWebPath != oldWebPath || gotSubPath != oldSubPath {
		t.Fatalf("settings partially changed after failed update: webPath=%q subPath=%q; want %q and %q", gotWebPath, gotSubPath, oldWebPath, oldSubPath)
	}
}
