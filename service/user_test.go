package service

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/security"
)

func TestAdminPasswordIsNeverSerialized(t *testing.T) {
	user := model.User{Username: "admin", Password: "$novapanel$argon2id$sensitive-hash"}
	encoded, err := json.Marshal(user)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "password") || strings.Contains(string(encoded), user.Password) {
		t.Fatalf("administrator password field leaked through JSON: %s", encoded)
	}
}

func TestUpdateFirstUserCreatesAndUpdatesUser(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "user-create-update.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	svc := &UserService{}
	if err := svc.UpdateFirstUser("alpha", "alpha-long-password"); err != nil {
		t.Fatalf("create first user: %v", err)
	}

	user, err := svc.GetFirstUser()
	if err != nil {
		t.Fatalf("get first user: %v", err)
	}
	valid, needsUpgrade, err := security.VerifyPassword(user.Password, "alpha-long-password")
	if user.Username != "alpha" || user.Password == "alpha-long-password" || err != nil || !valid || needsUpgrade {
		t.Fatalf("first user password was not securely stored: user=%#v valid=%v upgrade=%v err=%v", user, valid, needsUpgrade, err)
	}

	if err := svc.UpdateFirstUser("gamma", "gamma-long-password"); err != nil {
		t.Fatalf("update first user: %v", err)
	}

	user, err = svc.GetFirstUser()
	if err != nil {
		t.Fatalf("get first user after update: %v", err)
	}
	valid, needsUpgrade, err = security.VerifyPassword(user.Password, "gamma-long-password")
	if user.Username != "gamma" || user.Password == "gamma-long-password" || err != nil || !valid || needsUpgrade {
		t.Fatalf("updated password was not securely stored: user=%#v valid=%v upgrade=%v err=%v", user, valid, needsUpgrade, err)
	}
}

func TestCredentialUpdatesRejectInvalidAdminUsernames(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "user-invalid-name.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &UserService{}
	if err := svc.UpdateFirstUser("owner", "current-password"); err != nil {
		t.Fatalf("create owner: %v", err)
	}
	user, err := svc.GetFirstUser()
	if err != nil {
		t.Fatalf("read owner: %v", err)
	}
	invalidNames := []string{
		strings.Repeat("u", maxAdminUsernameBytes+1),
		"owner\nforged-log-entry",
	}
	for _, name := range invalidNames {
		if err := svc.UpdateFirstUser(name, "replacement-password"); err == nil {
			t.Errorf("UpdateFirstUser accepted username %q", name)
		}
		if err := svc.ChangePass(strconv.FormatUint(uint64(user.Id), 10), "current-password", name, "replacement-password"); err == nil {
			t.Errorf("ChangePass accepted username %q", name)
		}
	}
	stored, err := svc.GetFirstUser()
	if err != nil {
		t.Fatalf("reload owner: %v", err)
	}
	if stored.Username != "owner" {
		t.Fatalf("invalid update changed username to %q", stored.Username)
	}
	valid, _, err := security.VerifyPassword(stored.Password, "current-password")
	if err != nil || !valid {
		t.Fatalf("invalid username update changed password: valid=%v err=%v", valid, err)
	}
}

func TestAdminCredentialUpdatesRequire15UnicodeCodePoints(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "admin-password-minimum.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &UserService{}
	user, err := svc.GetFirstUser()
	if err != nil {
		t.Fatalf("get seeded administrator: %v", err)
	}
	legacyHash, err := security.HashUserPassword("admin", "admin")
	if err != nil {
		t.Fatalf("hash legacy password fixture: %v", err)
	}
	if err := database.GetDB().Model(&model.User{}).Where("id = ?", user.Id).Update("password", legacyHash).Error; err != nil {
		t.Fatalf("set legacy password fixture: %v", err)
	}

	if err := svc.UpdateFirstUser("admin", "short"); err == nil {
		t.Fatal("administrator reset accepted a password shorter than 15 characters")
	}
	if err := svc.ChangePass(strconv.FormatUint(uint64(user.Id), 10), "admin", "admin", strings.Repeat("a", 14)); err == nil {
		t.Fatal("administrator password change accepted a 14-character password")
	}

	newPassword := strings.Repeat("界", minAdminPasswordRunes)
	if err := svc.ChangePass(strconv.FormatUint(uint64(user.Id), 10), "admin", "admin", newPassword); err != nil {
		t.Fatalf("change legacy short password to 15 Unicode code points: %v", err)
	}
	updated, err := svc.GetFirstUser()
	if err != nil {
		t.Fatalf("reload administrator: %v", err)
	}
	valid, _, err := security.VerifyPassword(updated.Password, newPassword)
	if err != nil || !valid {
		t.Fatalf("Unicode password did not verify: valid=%v err=%v", valid, err)
	}
}

func TestDefaultAdminCredentialChangeIsRequiredOnlyOutsideDevelopment(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	if err := database.InitDB(filepath.Join(t.TempDir(), "default-credential-rotation.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &UserService{}
	if status, err := svc.GetCredentialChangeStatus("admin"); err != nil || status.Required {
		t.Fatalf("development default credentials should remain available: status=%#v err=%v", status, err)
	}

	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "")
	status, err := svc.GetCredentialChangeStatus("admin")
	if err != nil || !status.Required || status.UserID == 0 || status.Username != "admin" {
		t.Fatalf("production legacy default credentials were not marked for rotation: status=%#v err=%v", status, err)
	}
	if err := svc.UpdateFirstUser("secure-admin", "a-secure-password-with-15-chars"); err != nil {
		t.Fatalf("rotate default credentials: %v", err)
	}
	status, err = svc.GetCredentialChangeStatus("secure-admin")
	if err != nil || status.Required {
		t.Fatalf("rotated credentials still require change: status=%#v err=%v", status, err)
	}
}

func TestValidateAdminPasswordCountsUnicodeCodePoints(t *testing.T) {
	if err := validateAdminPassword(strings.Repeat("x", minAdminPasswordRunes-1)); err == nil {
		t.Fatal("14 code points were accepted")
	}
	if err := validateAdminPassword(strings.Repeat("x", minAdminPasswordRunes)); err != nil {
		t.Fatalf("15 ASCII code points rejected: %v", err)
	}
	if err := validateAdminPassword(strings.Repeat("界", minAdminPasswordRunes)); err != nil {
		t.Fatalf("15 multibyte code points rejected: %v", err)
	}
	if err := validateAdminPassword(string([]byte{0xff})); err == nil {
		t.Fatal("invalid UTF-8 password accepted")
	}
}

func TestAuthSessionEpochRotatesWithCredentialChanges(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "user-session-epoch.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &UserService{}
	if epoch, err := svc.GetAuthSessionEpoch(); err != nil || epoch != initialAuthSessionEpoch {
		t.Fatalf("initial auth session epoch = %d, err=%v", epoch, err)
	}
	if err := svc.UpdateFirstUser("admin", "first-long-password"); err != nil {
		t.Fatalf("set first password: %v", err)
	}
	if epoch, err := svc.GetAuthSessionEpoch(); err != nil || epoch != 2 {
		t.Fatalf("epoch after password reset = %d, err=%v", epoch, err)
	}
	loginName, loginEpoch, err := svc.LoginWithSessionEpoch("admin", "first-long-password", "192.0.2.1")
	if err != nil || loginName != "admin" || loginEpoch != 2 {
		t.Fatalf("login epoch snapshot = %q/%d, err=%v", loginName, loginEpoch, err)
	}

	user, err := svc.GetFirstUser()
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ChangePass(strconv.FormatUint(uint64(user.Id), 10), "first-long-password", "admin", "second-password"); err != nil {
		t.Fatalf("change password: %v", err)
	}
	if epoch, err := svc.GetAuthSessionEpoch(); err != nil || epoch != 3 {
		t.Fatalf("epoch after password change = %d, err=%v", epoch, err)
	}
	if _, _, err := svc.LoginWithSessionEpoch("admin", "first-long-password", "192.0.2.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password remained valid: %v", err)
	}
	loginName, loginEpoch, err = svc.LoginWithSessionEpoch("admin", "second-password", "192.0.2.1")
	if err != nil || loginName != "admin" || loginEpoch != 3 {
		t.Fatalf("new login epoch snapshot = %q/%d, err=%v", loginName, loginEpoch, err)
	}

	settings, err := (&SettingService{}).GetAllSetting()
	if err != nil {
		t.Fatal(err)
	}
	if _, exposed := (*settings)[authSessionEpochKey]; exposed {
		t.Fatal("internal auth session epoch was exposed in panel settings")
	}
}

func TestAuthSessionEpochRejectsCorruptValue(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "user-session-epoch-corrupt.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	if err := database.GetDB().Create(&model.Setting{Key: authSessionEpochKey, Value: "not-a-number"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := (&UserService{}).GetAuthSessionEpoch(); err == nil {
		t.Fatal("corrupt auth session epoch was accepted")
	}
}

func TestCredentialChangesRevokeOwnedAPITokens(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "credential-token-revocation.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &UserService{}
	if err := svc.UpdateFirstUser("admin", "first-long-password"); err != nil {
		t.Fatalf("set initial credentials: %v", err)
	}
	assertTokenCount := func(want int64) {
		t.Helper()
		var count int64
		if err := database.GetDB().Model(model.Tokens{}).Count(&count).Error; err != nil {
			t.Fatalf("count API tokens: %v", err)
		}
		if count != want {
			t.Fatalf("API token count = %d, want %d", count, want)
		}
	}

	if _, err := svc.AddToken("admin", 0, "before reset"); err != nil {
		t.Fatalf("add token before reset: %v", err)
	}
	if err := svc.UpdateFirstUser("admin", "second-password"); err != nil {
		t.Fatalf("reset credentials: %v", err)
	}
	assertTokenCount(0)

	if _, err := svc.AddToken("admin", 0, "before password change"); err != nil {
		t.Fatalf("add token before password change: %v", err)
	}
	user, err := svc.GetFirstUser()
	if err != nil {
		t.Fatalf("load administrator: %v", err)
	}
	if err := svc.ChangePass(strconv.FormatUint(uint64(user.Id), 10), "second-password", "admin", "third-long-password"); err != nil {
		t.Fatalf("change credentials: %v", err)
	}
	assertTokenCount(0)
}

func TestLoginDistinguishesInvalidCredentials(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "user-login.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	svc := &UserService{}
	if err := svc.UpdateFirstUser("alpha", "alpha-long-password"); err != nil {
		t.Fatalf("update first user: %v", err)
	}
	if _, err := svc.Login("alpha", "wrong", "192.0.2.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
	username, err := svc.Login("alpha", "alpha-long-password", "192.0.2.1")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if username != "alpha" {
		t.Fatalf("unexpected username: %q", username)
	}
	var stored model.User
	if err := database.GetDB().Where("username = ?", "alpha").First(&stored).Error; err != nil {
		t.Fatalf("read stored password: %v", err)
	}
	if stored.Password == "beta" {
		t.Fatal("login left the administrator password in plaintext")
	}
}

func TestLoginUpgradesLegacyPlaintextPassword(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "user-legacy-password.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &UserService{}
	if err := svc.UpdateFirstUser("legacy", "will-be-replaced"); err != nil {
		t.Fatalf("create test user: %v", err)
	}
	if err := database.GetDB().Model(&model.User{}).Where("username = ?", "legacy").Update("password", "legacy-cleartext").Error; err != nil {
		t.Fatalf("install legacy password fixture: %v", err)
	}
	if username, err := svc.Login("legacy", "legacy-cleartext", "192.0.2.1"); err != nil || username != "legacy" {
		t.Fatalf("legacy password login failed: username=%q err=%v", username, err)
	}
	var stored model.User
	if err := database.GetDB().Where("username = ?", "legacy").First(&stored).Error; err != nil {
		t.Fatalf("read upgraded password: %v", err)
	}
	valid, needsUpgrade, err := security.VerifyPassword(stored.Password, "legacy-cleartext")
	if err != nil || !valid || needsUpgrade || stored.Password == "legacy-cleartext" {
		t.Fatalf("legacy password was not migrated after login: valid=%v upgrade=%v err=%v", valid, needsUpgrade, err)
	}
}

func TestDefaultCredentialHealthSurvivesHashingAndPasswordChange(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	if err := database.InitDB(filepath.Join(t.TempDir(), "user-default-health.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	health := &HealthService{}
	if check := health.checkDefaultCredentials(); check.Status != "error" {
		t.Fatalf("hashed default credentials should be flagged, got %#v", check)
	}
	svc := &UserService{}
	if err := svc.UpdateFirstUser("admin", "changed-admin-password"); err != nil {
		t.Fatalf("change default credentials: %v", err)
	}
	if check := health.checkDefaultCredentials(); check.Status != "ok" {
		t.Fatalf("changed credentials should pass the default credential check, got %#v", check)
	}
}

func TestAddTokenRejectsMissingUser(t *testing.T) {
	workDir := t.TempDir()
	if err := database.InitDB(filepath.Join(workDir, "token-missing-user.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}

	svc := &UserService{}
	if _, err := svc.AddToken("does-not-exist", 0, "demo"); err == nil {
		t.Fatal("expected AddToken to fail for missing user")
	}

	var count int64
	if err := database.GetDB().Model(model.Tokens{}).Count(&count).Error; err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected no token rows for missing user, got %d", count)
	}
}

func TestTokenExpiryFromDaysRejectsNegativeAndOverflow(t *testing.T) {
	const now = int64(1_800_000_000)
	tests := []struct {
		name    string
		days    int64
		want    int64
		wantErr bool
	}{
		{name: "unlimited", days: 0, want: 0},
		{name: "thirty days", days: 30, want: now + 30*tokenExpirySecondsDay},
		{name: "negative means invalid rather than unlimited", days: -1, wantErr: true},
		{name: "multiplication overflow", days: maxUnixTimestamp, wantErr: true},
		{name: "timestamp addition overflow", days: (maxUnixTimestamp-now)/tokenExpirySecondsDay + 1, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := tokenExpiryFromDays(test.days, now)
			if (err != nil) != test.wantErr {
				t.Fatalf("tokenExpiryFromDays(%d) error = %v, wantErr %v", test.days, err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Fatalf("token expiry = %d, want %d", got, test.want)
			}
		})
	}
}

func TestAddTokenRejectsInvalidExpiryWithoutPersisting(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "token-invalid-expiry.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &UserService{}
	if err := svc.UpdateFirstUser("owner", "owner-long-password"); err != nil {
		t.Fatalf("create owner: %v", err)
	}
	for _, expiry := range []int64{-1, maxUnixTimestamp} {
		if _, err := svc.AddToken("owner", expiry, "invalid"); err == nil {
			t.Errorf("AddToken accepted expiry %d", expiry)
		}
	}
	var count int64
	if err := database.GetDB().Model(model.Tokens{}).Count(&count).Error; err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	if count != 0 {
		t.Fatalf("invalid expiry created %d tokens", count)
	}
}

func TestAddTokenRejectsOversizedDescriptionWithoutPersisting(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "token-description-size.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &UserService{}
	if err := svc.UpdateFirstUser("owner", "owner-long-password"); err != nil {
		t.Fatalf("create owner: %v", err)
	}
	if _, err := svc.AddToken("owner", 30, strings.Repeat("d", maxAPITokenDescriptionBytes+1)); err == nil {
		t.Fatal("AddToken accepted an oversized description")
	}
	var count int64
	if err := database.GetDB().Model(model.Tokens{}).Count(&count).Error; err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	if count != 0 {
		t.Fatalf("oversized description created %d tokens", count)
	}
}

func TestDeleteTokenIsScopedToOwningUser(t *testing.T) {
	if err := database.InitDB(filepath.Join(t.TempDir(), "token-owner-scope.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	svc := &UserService{}
	if err := svc.UpdateFirstUser("owner", "owner-long-password"); err != nil {
		t.Fatalf("create owner: %v", err)
	}
	if err := database.GetDB().Create(&model.User{Username: "other"}).Error; err != nil {
		t.Fatalf("create other user: %v", err)
	}
	secret, err := svc.AddToken("owner", 30, "owner token")
	if err != nil {
		t.Fatalf("create owner token: %v", err)
	}
	var token model.Tokens
	if err := database.GetDB().Where("user_id = (SELECT id FROM users WHERE username = ?)", "owner").First(&token).Error; err != nil {
		t.Fatalf("load owner token: %v", err)
	}
	if token.Token == secret || !security.VerifyAPIToken(token.Token, secret) {
		t.Fatal("API token was not stored as a one-way digest")
	}
	id := strconv.FormatUint(uint64(token.Id), 10)
	if err := svc.DeleteToken(id, "other"); err == nil {
		t.Fatal("a different user deleted this token")
	}
	if err := database.GetDB().First(&token, token.Id).Error; err != nil {
		t.Fatalf("token was deleted by a different user: %v", err)
	}
	if err := svc.DeleteToken(id, "owner"); err != nil {
		t.Fatalf("owner could not delete own token: %v", err)
	}
	if err := database.GetDB().First(&token, token.Id).Error; err == nil {
		t.Fatal("owner token still exists after deletion")
	}
}
