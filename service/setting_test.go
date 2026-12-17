package service

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/internal/testutil"
	"gorm.io/gorm"
)

func TestSettingServiceFileExistsStrict(t *testing.T) {
	svc := &SettingService{}
	workDir := t.TempDir()

	validFile := filepath.Join(workDir, "valid.pem")
	if err := os.WriteFile(validFile, []byte("data"), 0o644); err != nil {
		t.Fatalf("write valid file: %v", err)
	}
	if err := svc.fileExists(validFile); err != nil {
		t.Fatalf("expected valid file to pass: %v", err)
	}

	emptyFile := filepath.Join(workDir, "empty.pem")
	if err := os.WriteFile(emptyFile, []byte{}, 0o644); err != nil {
		t.Fatalf("write empty file: %v", err)
	}
	if err := svc.fileExists(emptyFile); err == nil {
		t.Fatal("expected empty file to fail")
	}

	dirPath := filepath.Join(workDir, "dir")
	if err := os.Mkdir(dirPath, 0o755); err != nil {
		t.Fatalf("mkdir dir: %v", err)
	}
	if err := svc.fileExists(dirPath); err == nil {
		t.Fatal("expected directory path to fail")
	}

	largeFile := filepath.Join(workDir, "large.pem")
	if err := os.WriteFile(largeFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("write oversized test file: %v", err)
	}
	if err := os.Truncate(largeFile, maxTLSMaterialBytes+1); err != nil {
		t.Fatalf("truncate oversized test file: %v", err)
	}
	if err := svc.fileExists(largeFile); err == nil {
		t.Fatal("expected oversized file to fail")
	}
}

func TestResolveAcmeCertFilesFromHome(t *testing.T) {
	homeDir := t.TempDir()
	domain := "tk.mile.news"
	certDir := filepath.Join(homeDir, ".acme.sh", domain+"_ecc")
	if err := os.MkdirAll(certDir, 0o755); err != nil {
		t.Fatalf("mkdir cert dir: %v", err)
	}
	certFile := filepath.Join(certDir, "fullchain.cer")
	keyFile := filepath.Join(certDir, domain+".key")
	if err := writeSelfSignedCert(certFile, keyFile, domain); err != nil {
		t.Fatalf("write cert files: %v", err)
	}

	gotCert, gotKey, ok := resolveAcmeCertFilesFromHome(homeDir, domain)
	if !ok {
		t.Fatal("expected cert files to resolve")
	}
	if gotCert != certFile || gotKey != keyFile {
		t.Fatalf("unexpected resolved files: got %s and %s", gotCert, gotKey)
	}
}

func TestResolveAcmeCertFilesRejectsDomainMismatch(t *testing.T) {
	homeDir := t.TempDir()
	certDomain := "tk.mile.news"
	requestDomain := "la.mile.news"
	certDir := filepath.Join(homeDir, ".acme.sh", certDomain+"_ecc")
	if err := os.MkdirAll(certDir, 0o755); err != nil {
		t.Fatalf("mkdir cert dir: %v", err)
	}

	certFile := filepath.Join(certDir, "fullchain.cer")
	keyFile := filepath.Join(certDir, certDomain+".key")
	if err := writeSelfSignedCert(certFile, keyFile, certDomain); err != nil {
		t.Fatalf("write self-signed cert: %v", err)
	}

	if _, _, ok := resolveAcmeCertFilesFromHome(homeDir, requestDomain); ok {
		t.Fatal("expected mismatched certificate to be rejected")
	}
}

func writeSelfSignedCert(certFile string, keyFile string, domain string) error {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}

	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName: domain,
		},
		DNSNames:  []string{domain},
		NotBefore: time.Now().Add(-time.Hour),
		NotAfter:  time.Now().Add(time.Hour),
		KeyUsage:  x509.KeyUsageDigitalSignature,
	}

	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &priv.PublicKey, priv)
	if err != nil {
		return err
	}

	certOut, err := os.Create(certFile)
	if err != nil {
		return err
	}
	defer certOut.Close()
	if err := pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		return err
	}

	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return err
	}
	keyOut, err := os.Create(keyFile)
	if err != nil {
		return err
	}
	defer keyOut.Close()
	if err := pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}); err != nil {
		return err
	}
	return nil
}

func TestFillSubCertFilesUsesSubDomainFirst(t *testing.T) {
	homeDir := t.TempDir()
	subDomain := "sub.example.com"
	webDomain := "web.example.com"
	subDir := filepath.Join(homeDir, ".acme.sh", subDomain)
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir cert dir: %v", err)
	}
	subCert := filepath.Join(subDir, "fullchain.cer")
	subKey := filepath.Join(subDir, subDomain+".key")
	if err := writeSelfSignedCert(subCert, subKey, subDomain); err != nil {
		t.Fatalf("write cert files: %v", err)
	}

	// exercise the helper directly with a map shaped like GetAllSetting output
	allSetting := map[string]string{
		"subDomain":   subDomain,
		"webDomain":   webDomain,
		"subMode":     "master",
		"subCertFile": "",
		"subKeyFile":  "",
	}

	certFile, keyFile, ok := resolveAcmeCertFilesFromHome(homeDir, subDomain)
	if !ok {
		t.Fatal("expected sub domain cert files to resolve")
	}
	if certFile != subCert || keyFile != subKey {
		t.Fatalf("unexpected cert file resolution: %s %s", certFile, keyFile)
	}

	// mimic the fill logic without hitting global HOME
	if allSetting["subCertFile"] == "" {
		allSetting["subCertFile"] = certFile
	}
	if allSetting["subKeyFile"] == "" {
		allSetting["subKeyFile"] = keyFile
	}

	if allSetting["subCertFile"] != subCert || allSetting["subKeyFile"] != subKey {
		t.Fatalf("expected sub cert fields to be filled: %#v", allSetting)
	}
}

func TestFillSubCertFilesReplacesMismatchedSubDomainCert(t *testing.T) {
	homeDir := t.TempDir()
	subDomain := "sub.example.com"
	webDomain := "web.example.com"

	subDir := filepath.Join(homeDir, ".acme.sh", subDomain+"_ecc")
	webDir := filepath.Join(homeDir, ".acme.sh", webDomain+"_ecc")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir sub cert dir: %v", err)
	}
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatalf("mkdir web cert dir: %v", err)
	}

	subCert := filepath.Join(subDir, "fullchain.cer")
	subKey := filepath.Join(subDir, subDomain+".key")
	webCert := filepath.Join(webDir, "fullchain.cer")
	webKey := filepath.Join(webDir, webDomain+".key")
	if err := writeSelfSignedCert(subCert, subKey, subDomain); err != nil {
		t.Fatalf("write sub cert files: %v", err)
	}
	if err := writeSelfSignedCert(webCert, webKey, webDomain); err != nil {
		t.Fatalf("write web cert files: %v", err)
	}

	allSetting := map[string]string{
		"subDomain":   subDomain,
		"webDomain":   webDomain,
		"subMode":     "master",
		"subCertFile": webCert,
		"subKeyFile":  webKey,
	}

	oldHome := os.Getenv("HOME")
	t.Cleanup(func() { _ = os.Setenv("HOME", oldHome) })
	if err := os.Setenv("HOME", homeDir); err != nil {
		t.Fatalf("set home: %v", err)
	}

	(&SettingService{}).fillSubCertFiles(allSetting)

	if allSetting["subCertFile"] != subCert || allSetting["subKeyFile"] != subKey {
		t.Fatalf("expected mismatched sub cert fields to be replaced: %#v", allSetting)
	}
}

func TestSettingSaveDefersManagedPanelForwardingToPostCommit(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("panel port forwarding is only exercised on linux")
	}
	forwardCalls := [][]string{
		{"scripts/hy2-forward.sh", "remove", "panel-web-port", "2095", "2095", "tcp,udp"},
		{"scripts/hy2-forward.sh", "apply", "panel-web-port", "3000", "3000", "tcp"},
		{"scripts/hy2-forward.sh", "remove", "panel-sub-port", "2096", "2096", "tcp,udp"},
		{"scripts/hy2-forward.sh", "apply", "panel-sub-port", "3001", "3001", "tcp"},
	}
	if testutil.SystemdPresent() {
		forwardCalls = append(forwardCalls, []string{"scripts/login-guard.sh", "sync", "3000", ""})
	}
	hostCommands := testutil.NewHostCommandSandbox(t, forwardCalls...)

	originalPorts := getSSHListenPorts()
	t.Cleanup(func() {
		_ = storeSSHListenPorts(originalPorts, nil)
	})
	if err := storeSSHListenPorts([]int{2222}, nil); err != nil {
		t.Fatalf("store ssh listen ports: %v", err)
	}

	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "settings.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get wd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir workdir: %v", err)
	}

	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatalf("init default settings: %v", err)
	}

	tx := database.GetDB().Begin()
	if tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}

	postCommit, err := svc.Save(tx, json.RawMessage(`{
		"webPort":"3000",
		"subPort":"3001"
	}`))
	if err != nil {
		tx.Rollback()
		t.Fatalf("save settings: %v", err)
	}
	if postCommit == nil {
		tx.Rollback()
		t.Fatal("expected post-commit action for panel port change")
	}
	hostCommands.AssertCalls(t, nil)

	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	if err := postCommit(); err != nil {
		t.Fatalf("run post-commit: %v", err)
	}
	wantHostCalls := [][]string{{"ufw", "status"}}
	for _, call := range forwardCalls {
		wantHostCalls = append(wantHostCalls, append([]string{"bash"}, call...))
	}
	hostCommands.AssertCalls(t, wantHostCalls)
}

func TestGetAllSettingInitializesAnEmptySettingsTable(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "defaults.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	svc := &SettingService{}
	if err := svc.ResetSettings(); err != nil {
		t.Fatalf("reset settings: %v", err)
	}

	allSetting, err := svc.GetAllSetting()
	if err != nil {
		t.Fatalf("get all settings: %v", err)
	}
	if (*allSetting)["webPort"] != "2095" || (*allSetting)["subPort"] != "2096" {
		t.Fatalf("missing default settings in response: %#v", *allSetting)
	}

	var count int64
	if err := database.GetDB().Model(model.Setting{}).Count(&count).Error; err != nil {
		t.Fatalf("count settings: %v", err)
	}
	if count == 0 {
		t.Fatal("expected fresh settings defaults to be initialized")
	}
}

func TestEffectivePanelListenAddress(t *testing.T) {
	for _, tc := range []struct {
		name     string
		devAdmin string
		listen   string
		want     string
	}{
		{name: "development empty address is loopback", devAdmin: "1", listen: "", want: "127.0.0.1"},
		{name: "development IPv4 wildcard is loopback", devAdmin: "1", listen: "0.0.0.0", want: "127.0.0.1"},
		{name: "development IPv6 wildcard is loopback", devAdmin: "1", listen: "::", want: "127.0.0.1"},
		{name: "development LAN address is loopback", devAdmin: "1", listen: "192.168.50.1", want: "127.0.0.1"},
		{name: "production empty address is preserved", devAdmin: "", listen: "", want: ""},
		{name: "production wildcard remains explicit", devAdmin: "", listen: "::", want: "::"},
		{name: "production explicit address remains explicit", devAdmin: "", listen: "192.168.50.1", want: "192.168.50.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", tc.devAdmin)
			if got := effectivePanelListenAddress(tc.listen); got != tc.want {
				t.Fatalf("effectivePanelListenAddress(%q) = %q, want %q", tc.listen, got, tc.want)
			}
		})
	}
}

func TestDevelopmentListenGettersDefaultUnsetListenersToLoopback(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	if err := database.InitDB(filepath.Join(t.TempDir(), "development-listeners.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	settings := &SettingService{}
	if err := settings.ResetSettings(); err != nil {
		t.Fatalf("initialize settings: %v", err)
	}

	for _, tc := range []struct {
		name string
		get  func() (string, error)
	}{
		{name: "panel", get: settings.GetListen},
		{name: "subscription", get: settings.GetSubListen},
	} {
		got, err := tc.get()
		if err != nil || got != "127.0.0.1" {
			t.Fatalf("%s listener = %q, err=%v; want loopback", tc.name, got, err)
		}
	}

	stored, err := settings.GetAllSetting()
	if err != nil {
		t.Fatalf("read stored settings: %v", err)
	}
	if (*stored)["webListen"] != "" || (*stored)["subListen"] != "" {
		t.Fatalf("runtime default modified persisted settings: web=%q sub=%q", (*stored)["webListen"], (*stored)["subListen"])
	}
}

func TestResetSettingsPreservesAuthSessionEpoch(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "reset-session-epoch.db")); err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Transaction(database.RotateAuthSessionEpoch); err != nil {
		t.Fatal(err)
	}
	before, err := database.GetAuthSessionEpoch(database.GetDB())
	if err != nil {
		t.Fatal(err)
	}
	if err := database.RevokeSession(database.GetDB(), "id:test-session"); err != nil {
		t.Fatal(err)
	}
	if err := (&SettingService{}).ResetSettings(); err != nil {
		t.Fatal(err)
	}
	after, err := database.GetAuthSessionEpoch(database.GetDB())
	if err != nil || after != before {
		t.Fatalf("session epoch before=%d after=%d err=%v", before, after, err)
	}
	settings, err := (&SettingService{}).GetAllSetting()
	if err != nil {
		t.Fatalf("restore defaults after reset: %v", err)
	}
	if revoked, err := database.IsSessionRevoked(database.GetDB(), "id:test-session"); err != nil || !revoked {
		t.Fatalf("reset lost session revocation: %v %v", revoked, err)
	}
	for key := range *settings {
		if strings.HasPrefix(key, database.SessionRevocationPrefix) {
			t.Fatalf("internal revocation leaked into settings: %q", key)
		}
	}
}

func TestSettingSaveRejectsInternalSessionSecurityKeys(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "internal-session-settings.db")); err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Transaction(database.RotateAuthSessionEpoch); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"authSessionEpoch":"1"}`,
		`{"auth-revoked:synthetic":"1"}`,
	} {
		tx := database.GetDB().Begin()
		_, err := (&SettingService{}).Save(tx, json.RawMessage(body))
		tx.Rollback()
		if err == nil || !strings.Contains(err.Error(), "internal session security") {
			t.Fatalf("internal setting accepted: %s, err=%v", body, err)
		}
	}
	if epoch, err := database.GetAuthSessionEpoch(database.GetDB()); err != nil || epoch != database.InitialAuthSessionEpoch+1 {
		t.Fatalf("session epoch changed: %d, %v", epoch, err)
	}
}

func TestGetAllSettingRejectsPartialSettingsWithoutRepairing(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "partial-settings.db")); err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Create(&model.Setting{Key: "webPort", Value: "2095"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := (&SettingService{}).GetAllSetting(); err == nil || !strings.Contains(err.Error(), "settings are incomplete") {
		t.Fatalf("partial settings should fail explicitly, got %v", err)
	}
	var count int64
	if err := database.GetDB().Model(&model.Setting{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("partial settings were silently filled; row count=%d", count)
	}
}

func TestGetStringRejectsDeletedDefaultInsteadOfFallingBack(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "deleted-setting.db")); err != nil {
		t.Fatal(err)
	}
	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	if err := database.GetDB().Where("key = ?", "webPort").Delete(&model.Setting{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetPort(); err == nil || !strings.Contains(err.Error(), "settings are incomplete") {
		t.Fatalf("missing persisted setting should fail rather than return a fallback: %v", err)
	}
}

func TestSettingSaveCreatesMissingKeys(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "missing-keys.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	svc := &SettingService{}
	if err := svc.ResetSettings(); err != nil {
		t.Fatalf("reset settings: %v", err)
	}

	tx := database.GetDB().Begin()
	if tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}

	postCommit, err := svc.Save(tx, json.RawMessage(`{
		"webPort":"4000",
		"subPort":"4001"
	}`))
	if err != nil {
		tx.Rollback()
		t.Fatalf("save settings with missing keys: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	if postCommit != nil {
		_ = postCommit
	}

	webPort, err := svc.getString("webPort")
	if err != nil {
		t.Fatalf("load webPort: %v", err)
	}
	subPort, err := svc.getString("subPort")
	if err != nil {
		t.Fatalf("load subPort: %v", err)
	}
	if webPort != "4000" || subPort != "4001" {
		t.Fatalf("expected upserted setting values, got webPort=%s subPort=%s", webPort, subPort)
	}
}

func TestSettingSaveNormalizesPaths(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "normalize-paths.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatalf("init default settings: %v", err)
	}

	tx := database.GetDB().Begin()
	if tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}

	postCommit, err := svc.Save(tx, json.RawMessage(`{
		"webPath":"panel",
		"subPath":"sub"
	}`))
	if err != nil {
		tx.Rollback()
		t.Fatalf("save settings: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	if postCommit != nil {
		t.Fatal("did not expect post-commit action for path-only changes")
	}

	webPath, err := svc.GetWebPath()
	if err != nil {
		t.Fatalf("get webPath: %v", err)
	}
	subPath, err := svc.GetSubPath()
	if err != nil {
		t.Fatalf("get subPath: %v", err)
	}
	if webPath != "/panel/" || subPath != "/sub/" {
		t.Fatalf("expected normalized paths, got webPath=%s subPath=%s", webPath, subPath)
	}
}

func TestRoutePathPrefixesRejectUnsafeGinAndURLSyntax(t *testing.T) {
	valid := []string{"/", "/app/", "/custom-v2/path_1/", "/订阅/线路/"}
	for _, path := range valid {
		if err := validateRoutePathPrefix(path); err != nil {
			t.Errorf("valid path %q rejected: %v", path, err)
		}
	}

	invalid := []string{
		"sub//path/",
		"/sub//path/",
		"/sub/:param/",
		"/sub/*rest/",
		"/sub/?format=clash/",
		"/sub/#section/",
		"/sub/%2Fsecret/",
		"/sub\\path/",
		"/sub path/",
		"/./sub/",
		"/sub/../private/",
		"/" + strings.Repeat("a", 256) + "/",
	}
	for _, path := range invalid {
		if err := validateRoutePathPrefix(path); err == nil {
			t.Errorf("unsafe path %q accepted", path)
		}
	}
}

func TestSettingsRejectInvalidRequiredNumbersBeforeCommit(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "required-numbers.db")); err != nil {
		t.Fatal(err)
	}
	settings := &SettingService{}
	before, err := settings.GetAllSetting()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ key, value string }{
		{"webPort", ""}, {"subPort", ""}, {"sessionMaxAge", ""}, {"subUpdates", ""}, {"subUpdates", "not-a-number"},
	} {
		update := map[string]string{test.key: test.value, "webPath": "/uncommitted/"}
		data, err := json.Marshal(update)
		if err != nil {
			t.Fatal(err)
		}
		if report, err := (&ConfigService{}).PreflightSave("settings", "set", data, "", "localhost"); err == nil || report.Valid {
			t.Errorf("preflight accepted %s=%q", test.key, test.value)
		}
		if err := settings.SaveValuesAtomic(update); err == nil {
			t.Errorf("save accepted %s=%q", test.key, test.value)
		}
		for key := range update {
			if got, err := settings.getString(key); err != nil || got != (*before)[key] {
				t.Fatalf("invalid update changed %s=%q, err=%v", key, got, err)
			}
		}
	}
	if err := settings.SaveValuesAtomic(map[string]string{"subUpdates": "0", "sessionMaxAge": "0"}); err != nil {
		t.Fatalf("zero defaults rejected: %v", err)
	}
}

func TestSessionMaxAgeValidationPreventsCookieSecondsOverflow(t *testing.T) {
	svc := &SettingService{}
	maxMinutes := int(^uint(0)>>1) / 60
	valid := []string{"0", "1", strconv.Itoa(maxMinutes)}
	for _, value := range valid {
		if err := svc.validateSettingValue("sessionMaxAge", value); err != nil {
			t.Errorf("valid sessionMaxAge %q rejected: %v", value, err)
		}
	}

	invalid := []string{"", "-1", "not-a-number", strconv.Itoa(maxMinutes + 1)}
	for _, value := range invalid {
		if err := svc.validateSettingValue("sessionMaxAge", value); err == nil {
			t.Errorf("invalid sessionMaxAge %q accepted", value)
		}
	}
}

func TestTimeLocationValidationRejectsInvalidZones(t *testing.T) {
	svc := &SettingService{}
	for _, value := range []string{"UTC", "Asia/Shanghai", " America/Los_Angeles "} {
		if err := svc.validateSettingValue("timeLocation", value); err != nil {
			t.Errorf("valid timeLocation %q rejected: %v", value, err)
		}
	}
	for _, value := range []string{"", "   ", "Not/A_Real_Zone"} {
		if err := svc.validateSettingValue("timeLocation", value); err == nil {
			t.Errorf("invalid timeLocation %q accepted", value)
		}
	}
	if got := svc.normalizeSettingValue("timeLocation", "  Asia/Shanghai  "); got != "Asia/Shanghai" {
		t.Fatalf("timeLocation normalization = %q, want trimmed IANA name", got)
	}
	if !hasTrafficBudgetSettingChange(map[string]string{"timeLocation": "UTC"}) {
		t.Fatal("time-zone changes must reconcile the VPS traffic budget")
	}
}

func TestChangingTimeLocationReschedulesMonthlyClientsWithoutResettingUsage(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "time-location-client-resets.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	oldReset := nextClientMonthlyReset(now, shanghai)
	clients := []model.Client{
		{
			Enable: true, Name: "enabled-monthly", AutoReset: true, NextReset: oldReset,
			Up: 12, Down: 34, TotalUp: 56, TotalDown: 78,
		},
		{
			Enable: false, ManualDisabled: true, Name: "disabled-monthly", AutoReset: true, NextReset: oldReset,
			Up: 21, Down: 43, TotalUp: 65, TotalDown: 87,
		},
		{
			Enable: true, Name: "delayed-monthly", AutoReset: true, DelayStart: true, NextReset: 0,
			Up: 9, Down: 8, TotalUp: 7, TotalDown: 6,
		},
	}
	if err := db.Create(&clients).Error; err != nil {
		t.Fatal(err)
	}

	var changed map[string]string
	if err := db.Transaction(func(tx *gorm.DB) error {
		var err error
		changed, _, err = (&SettingService{}).persistSettingsTx(tx, map[string]string{"timeLocation": "UTC"})
		return err
	}); err != nil {
		t.Fatalf("save panel timezone: %v", err)
	}
	if changed["timeLocation"] != "UTC" {
		t.Fatalf("changed timezone settings = %#v", changed)
	}
	var saved []model.Client
	if err := db.Order("name ASC").Find(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if len(saved) != 3 {
		t.Fatalf("saved client count = %d, want 3", len(saved))
	}
	var commonReset int64
	for _, client := range saved {
		switch client.Name {
		case "enabled-monthly", "disabled-monthly":
			if !isClientMonthlyReset(client.NextReset, time.UTC) || client.NextReset <= time.Now().Unix() {
				t.Fatalf("client %q has invalid persisted UTC reset time %d", client.Name, client.NextReset)
			}
			if client.NextReset == oldReset {
				t.Fatalf("client %q retained its old timezone reset %s", client.Name, time.Unix(client.NextReset, 0))
			}
			if commonReset == 0 {
				commonReset = client.NextReset
			} else if client.NextReset != commonReset {
				t.Fatalf("monthly clients received different reset times: %d and %d", commonReset, client.NextReset)
			}
		case "delayed-monthly":
			if client.NextReset != 0 {
				t.Fatalf("delayed client's reset schedule changed to %d", client.NextReset)
			}
		default:
			t.Fatalf("unexpected saved client %q", client.Name)
		}
	}
	for _, want := range clients {
		var got model.Client
		if err := db.Where("name = ?", want.Name).First(&got).Error; err != nil {
			t.Fatal(err)
		}
		if got.Up != want.Up || got.Down != want.Down || got.TotalUp != want.TotalUp || got.TotalDown != want.TotalDown {
			t.Fatalf("timezone change altered usage for %q: up/down=%d/%d total=%d/%d", got.Name, got.Up, got.Down, got.TotalUp, got.TotalDown)
		}
	}
}

func TestRestorePanelRestartSettingsRestoresMonthlyTimezoneUnlessEdited(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "rollback-monthly-timezone.db")); err != nil {
		t.Fatal(err)
	}
	settings := &SettingService{}
	before, err := settings.GetPanelRestartSettings()
	if err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	client := model.Client{Enable: true, Name: "monthly", AutoReset: true, Up: 12, Down: 34}
	if err := db.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	attempt := map[string]string{"timeLocation": "UTC"}
	for _, newerZone := range []string{"", "Asia/Tokyo"} {
		if err := settings.SaveValuesAtomic(attempt); err != nil {
			t.Fatal(err)
		}
		wantZone := before["timeLocation"]
		if newerZone != "" {
			if err := settings.SaveValuesAtomic(map[string]string{"timeLocation": newerZone}); err != nil {
				t.Fatal(err)
			}
			wantZone = newerZone
		}
		if err := settings.RestorePanelRestartSettingsIfUnchanged(attempt, before); err != nil {
			t.Fatal(err)
		}
		zone, err := settings.GetTimeLocation()
		if err != nil || zone.String() != wantZone {
			t.Fatalf("restored timezone = %v, err=%v, want %s", zone, err, wantZone)
		}
		var saved model.Client
		if err := db.First(&saved, client.Id).Error; err != nil {
			t.Fatal(err)
		}
		if !isClientMonthlyReset(saved.NextReset, zone) || saved.Up != client.Up || saved.Down != client.Down {
			t.Fatalf("restored monthly client in %s has next reset %v, usage %d/%d", zone, time.Unix(saved.NextReset, 0).In(zone), saved.Up, saved.Down)
		}
	}
}

func TestGetAllSettingHidesTrafficBudgetCycleIdentity(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "traffic-budget-internal-setting.db")); err != nil {
		t.Fatal(err)
	}
	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	if err := svc.saveSetting(trafficBudgetCycleIdentityKey, "v1|1|0|Asia/Shanghai"); err != nil {
		t.Fatal(err)
	}
	settings, err := svc.GetAllSetting()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := (*settings)[trafficBudgetCycleIdentityKey]; exists {
		t.Fatal("internal traffic budget cycle identity was exposed in panel settings")
	}
}

func TestGetAllSettingHidesAndSaveIgnoresTrafficBudgetRuntimeState(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "traffic-budget-runtime-state.db")); err != nil {
		t.Fatal(err)
	}
	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		"trafficBudgetPeriodStart":    "100",
		"trafficBudgetAccumulatedRx":  "200",
		"trafficBudgetAccumulatedTx":  "300",
		"trafficBudgetLastRx":         "400",
		"trafficBudgetLastTx":         "500",
		"trafficBudgetLastInterface":  "eth0",
		trafficBudgetCycleIdentityKey: "v1|31|8|Asia/Shanghai",
		trafficBudgetBootIDKey:        "boot-id",
		trafficBudgetIfIndexKey:       "2",
		trafficBudgetSampleTimeKey:    "600",
		trafficBudgetUncertainKey:     "true",
	}
	for key, value := range values {
		if err := svc.saveSetting(key, value); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}

	settings, err := svc.GetAllSetting()
	if err != nil {
		t.Fatal(err)
	}
	for key := range values {
		if _, exists := (*settings)[key]; exists {
			t.Errorf("internal traffic-budget field %s was returned to the settings page", key)
		}
	}

	for key, value := range values {
		if err := svc.SaveValuesAtomic(map[string]string{key: "stale-value"}); err != nil {
			t.Errorf("ignore stale write to %s: %v", key, err)
			continue
		}
		var stored string
		if err := database.GetDB().Raw("SELECT value FROM settings WHERE key = ?", key).Scan(&stored).Error; err != nil {
			t.Errorf("read back %s: %v", key, err)
			continue
		}
		if stored != value {
			t.Errorf("stale write changed %s to %q, want %q", key, stored, value)
		}
	}
}

func TestSettingsPreflightAndSaveRejectInvalidTLSKeyPairs(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "setting-invalid-tls.db")); err != nil {
		t.Fatal(err)
	}
	settings := &SettingService{}
	if _, err := settings.GetAllSetting(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certOne, keyOne := filepath.Join(dir, "one.crt"), filepath.Join(dir, "one.key")
	certTwo, keyTwo := filepath.Join(dir, "two.crt"), filepath.Join(dir, "two.key")
	if err := writeSelfSignedCert(certOne, keyOne, "panel-one.example"); err != nil {
		t.Fatal(err)
	}
	if err := writeSelfSignedCert(certTwo, keyTwo, "panel-two.example"); err != nil {
		t.Fatal(err)
	}
	service := &ConfigService{}
	for _, tc := range []struct {
		name     string
		settings map[string]string
	}{
		{name: "mismatched key", settings: map[string]string{"webCertFile": certOne, "webKeyFile": keyTwo}},
		{name: "certificate without key", settings: map[string]string{"webCertFile": certOne}},
		{name: "key without certificate", settings: map[string]string{"webKeyFile": keyOne}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.settings)
			if err != nil {
				t.Fatal(err)
			}
			if report, err := service.PreflightSave("settings", "set", data, "", "localhost"); err == nil || report == nil || report.Valid {
				t.Fatalf("preflight accepted invalid TLS pair: report=%+v err=%v", report, err)
			}
			if _, changed, err := service.Save("settings", "set", data, "", "test", "localhost"); err == nil || changed {
				t.Fatalf("save accepted invalid TLS pair: changed=%v err=%v", changed, err)
			}
			stored, err := settings.GetAllSetting()
			if err != nil {
				t.Fatal(err)
			}
			if (*stored)["webCertFile"] != "" || (*stored)["webKeyFile"] != "" {
				t.Fatalf("invalid TLS settings were persisted: cert=%q key=%q", (*stored)["webCertFile"], (*stored)["webKeyFile"])
			}
		})
	}

	valid, err := json.Marshal(map[string]string{"webCertFile": certOne, "webKeyFile": keyOne})
	if err != nil {
		t.Fatal(err)
	}
	if report, err := service.PreflightSave("settings", "set", valid, "", "localhost"); err != nil || report == nil || !report.Valid {
		t.Fatalf("preflight rejected a matching TLS pair: report=%+v err=%v", report, err)
	}
}

func TestRestoreSettingRequirementsMatchPanelDefaults(t *testing.T) {
	defaultKeys := make(map[string]struct{}, len(defaultValueMap))
	for key := range defaultValueMap {
		defaultKeys[key] = struct{}{}
	}
	requiredKeys := make(map[string]struct{})
	for _, key := range database.CurrentRequiredSettingKeys() {
		if _, duplicate := requiredKeys[key]; duplicate {
			t.Errorf("duplicate restore-required setting key %q", key)
		}
		requiredKeys[key] = struct{}{}
		if _, exists := defaultKeys[key]; !exists {
			t.Errorf("restore requires setting %q without a panel default", key)
		}
	}
	for key := range defaultKeys {
		if _, exists := requiredKeys[key]; !exists {
			t.Errorf("panel default setting %q is not required by restore validation", key)
		}
	}
}

func TestSettingSaveRejectsUnsafeRoutePrefixes(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "unsafe-route-prefix.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatalf("init default settings: %v", err)
	}

	for _, test := range []struct {
		key   string
		value string
	}{
		{key: "webPath", value: "panel/*rest"},
		{key: "subPath", value: "sub/:id"},
	} {
		t.Run(test.key, func(t *testing.T) {
			raw, err := json.Marshal(map[string]string{test.key: test.value})
			if err != nil {
				t.Fatal(err)
			}
			tx := database.GetDB().Begin()
			if tx.Error != nil {
				t.Fatalf("begin tx: %v", tx.Error)
			}
			if _, err := svc.Save(tx, raw); err == nil {
				_ = tx.Rollback()
				t.Fatalf("unsafe %s accepted", test.key)
			}
			_ = tx.Rollback()
			stored, err := svc.getString(test.key)
			if err != nil {
				t.Fatalf("read %s: %v", test.key, err)
			}
			if strings.Contains(stored, "*") || strings.Contains(stored, ":id") {
				t.Fatalf("unsafe %s persisted: %q", test.key, stored)
			}
		})
	}
}

func TestRoutePathSettersAndGettersValidate(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "route-prefix-accessors.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatalf("init default settings: %v", err)
	}

	if err := svc.SetWebPath("panel/*rest"); err == nil {
		t.Fatal("webPath setter accepted a Gin catch-all")
	}
	if err := svc.SetSubPath("sub/:id"); err == nil {
		t.Fatal("subPath setter accepted a Gin parameter")
	}
	if err := svc.SetWebPath("panel-v2/private"); err != nil {
		t.Fatalf("webPath setter rejected safe path: %v", err)
	}
	if err := svc.SetSubPath("subscriptions/v2"); err != nil {
		t.Fatalf("subPath setter rejected safe path: %v", err)
	}

	if err := svc.setString("webPath", "/panel/*rest/"); err != nil {
		t.Fatalf("seed legacy invalid webPath: %v", err)
	}
	if _, err := svc.GetWebPath(); err == nil {
		t.Fatal("webPath getter allowed invalid persisted route syntax")
	}
	if err := svc.setString("subPath", "/sub/*rest/"); err != nil {
		t.Fatalf("seed legacy invalid subPath: %v", err)
	}
	if _, err := svc.GetSubPath(); err == nil {
		t.Fatal("subPath getter allowed invalid persisted route syntax")
	}
	if _, err := svc.GetFinalSubURI("example.com"); err == nil {
		t.Fatal("subscription URI getter allowed invalid persisted route syntax")
	}
}

func TestSettingSaveReturnsNoChangesForIdenticalPayload(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "setting-no-changes.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatalf("init default settings: %v", err)
	}

	tx := database.GetDB().Begin()
	if tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}

	postCommit, err := svc.Save(tx, json.RawMessage(`{
		"webPort":"2095",
		"subPort":"2096",
		"webPath":"/app/",
		"subPath":"/sub/"
	}`))
	if err == nil || err != ErrNoChanges {
		tx.Rollback()
		t.Fatalf("expected ErrNoChanges, got postCommitNil=%t err=%v", postCommit == nil, err)
	}
	_ = tx.Rollback()
}

func TestSettingSaveTriggersSubServerRestartForSubDomainChange(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "setting-sub-restart.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	homeDir := t.TempDir()
	certDir := filepath.Join(homeDir, ".acme.sh", "cn2.example.com_ecc")
	if err := os.MkdirAll(certDir, 0o755); err != nil {
		t.Fatalf("mkdir cert dir: %v", err)
	}
	certFile := filepath.Join(certDir, "fullchain.cer")
	keyFile := filepath.Join(certDir, "cn2.example.com.key")
	if err := writeSelfSignedCert(certFile, keyFile, "cn2.example.com"); err != nil {
		t.Fatalf("write cert files: %v", err)
	}
	oldHome := os.Getenv("HOME")
	t.Cleanup(func() { _ = os.Setenv("HOME", oldHome) })
	if err := os.Setenv("HOME", homeDir); err != nil {
		t.Fatalf("set home: %v", err)
	}

	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatalf("init default settings: %v", err)
	}

	restartCount := 0
	oldRestart := subServerRestartFunc
	subServerRestartFunc = func() error {
		restartCount++
		return nil
	}
	t.Cleanup(func() { subServerRestartFunc = oldRestart })

	tx := database.GetDB().Begin()
	if tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}

	postCommit, err := svc.Save(tx, json.RawMessage(`{
		"subMode":"master",
		"subDomain":"cn2.example.com"
	}`))
	if err != nil {
		tx.Rollback()
		t.Fatalf("save settings: %v", err)
	}
	if postCommit == nil {
		tx.Rollback()
		t.Fatal("expected post-commit action for subDomain change")
	}

	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	if err := postCommit(); err != nil {
		t.Fatalf("run post-commit: %v", err)
	}
	if restartCount != 1 {
		t.Fatalf("expected sub server restart once, got %d", restartCount)
	}

	if got, err := svc.GetSubCertFile(); err != nil || got != certFile {
		t.Fatalf("expected sub cert to be auto-filled, got %q err=%v", got, err)
	}
	if got, err := svc.GetSubKeyFile(); err != nil || got != keyFile {
		t.Fatalf("expected sub key to be auto-filled, got %q err=%v", got, err)
	}
}

func TestSaveConfigReturnsNoChangesForIdenticalPayload(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "config-no-changes.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatalf("init default settings: %v", err)
	}

	payload := json.RawMessage(`{"log":{"level":"warn"},"dns":{"servers":[],"rules":[]},"route":{"rules":[]},"experimental":{}}`)

	tx := database.GetDB().Begin()
	if tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}
	if err := svc.SaveConfig(tx, payload); err != nil {
		tx.Rollback()
		t.Fatalf("seed config: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit seed config: %v", err)
	}

	tx = database.GetDB().Begin()
	if tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}

	if err := svc.SaveConfig(tx, payload); err == nil || err != ErrNoChanges {
		tx.Rollback()
		t.Fatalf("expected ErrNoChanges, got %v", err)
	}
	_ = tx.Rollback()
}

func TestSaveConfigRejectsAmbiguousSingBox116FieldsWithoutChangingStoredConfig(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "config-singbox116.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &SettingService{}
	if _, err := svc.GetAllSetting(); err != nil {
		t.Fatalf("initialize settings: %v", err)
	}
	before := `{"dns":{"servers":[],"rules":[]},"route":{"rules":[]}}`
	if err := svc.SetConfig(before); err != nil {
		t.Fatalf("seed valid config: %v", err)
	}
	storedBefore, err := svc.GetConfig()
	if err != nil {
		t.Fatalf("read initial config: %v", err)
	}

	tx := database.GetDB().Begin()
	if tx.Error != nil {
		t.Fatalf("begin transaction: %v", tx.Error)
	}
	invalid := json.RawMessage(`{"dns":{"servers":[],"rules":[{"action":"route","server":"local","strategy":"ipv4_only"}]},"route":{"rules":[]}}`)
	if err := svc.SaveConfig(tx, invalid); err == nil || !strings.Contains(err.Error(), "dns.rules[0].strategy") {
		_ = tx.Rollback()
		t.Fatalf("expected path-specific 1.16 compatibility error, got %v", err)
	}
	_ = tx.Rollback()

	storedAfter, err := svc.GetConfig()
	if err != nil {
		t.Fatalf("read stored config after rejection: %v", err)
	}
	if storedAfter != storedBefore {
		t.Fatalf("rejected config changed persisted settings\nbefore: %s\nafter: %s", storedBefore, storedAfter)
	}
}
