package database

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/CatMsg/NovaPanel/database/model"

	"gorm.io/gorm"
)

func TestSessionRevocationPersistsAndIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "revocations.db")
	if err := InitDB(path); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := RevokeSession(GetDB(), "id:synthetic-session"); err != nil {
			t.Fatal(err)
		}
	}
	if err := CloseDB(); err != nil {
		t.Fatal(err)
	}
	if err := InitDB(path); err != nil {
		t.Fatal(err)
	}
	if revoked, err := IsSessionRevoked(GetDB(), "id:synthetic-session"); err != nil || !revoked {
		t.Fatalf("revocation lost after reopen: revoked=%v err=%v", revoked, err)
	}
	if revoked, err := IsSessionRevoked(GetDB(), "id:other-session"); err != nil || revoked {
		t.Fatalf("unrelated session affected: revoked=%v err=%v", revoked, err)
	}
}

func TestSessionRevocationExpiryAndPruningPreserveLegacyFailClosed(t *testing.T) {
	if err := InitDB(filepath.Join(t.TempDir(), "revocation-expiry.db")); err != nil {
		t.Fatal(err)
	}
	db := GetDB()
	now := time.Now().Unix()
	testRows := []struct {
		identity string
		value    string
		wantLive bool
		wantGone bool
	}{
		{identity: "expired", value: sessionRevocationExpiryPrefix + strconv.FormatInt(now-1, 10), wantGone: true},
		{identity: "active", value: sessionRevocationExpiryPrefix + strconv.FormatInt(now+3600, 10), wantLive: true},
		{identity: "legacy", value: "1", wantLive: true},
		{identity: "malformed", value: sessionRevocationExpiryPrefix + "not-a-time", wantLive: true},
	}
	for _, test := range testRows {
		if err := db.Create(&model.Setting{Key: sessionRevocationKey(test.identity), Value: test.value}).Error; err != nil {
			t.Fatalf("seed %s revocation: %v", test.identity, err)
		}
	}

	if err := pruneExpiredSessionRevocations(db, now); err != nil {
		t.Fatalf("prune expired revocations: %v", err)
	}
	for _, test := range testRows {
		revoked, err := IsSessionRevoked(db, test.identity)
		if err != nil || revoked != test.wantLive {
			t.Errorf("%s revocation = %v, %v; want active=%v", test.identity, revoked, err, test.wantLive)
		}
		var count int64
		if err := db.Model(&model.Setting{}).Where("key = ?", sessionRevocationKey(test.identity)).Count(&count).Error; err != nil {
			t.Fatalf("count %s revocation: %v", test.identity, err)
		}
		if test.wantGone && count != 0 {
			t.Errorf("expired revocation row was not pruned")
		}
		if !test.wantGone && count != 1 {
			t.Errorf("active/legacy/malformed revocation row was removed")
		}
	}

	if err := db.Create(&model.Setting{Key: sessionRevocationKey("id:read-expired"), Value: sessionRevocationExpiryPrefix + strconv.FormatInt(now-1, 10)}).Error; err != nil {
		t.Fatalf("seed expired read state: %v", err)
	}
	_, revoked, err := ReadSessionState(db, "id:read-expired")
	if err != nil || revoked {
		t.Fatalf("expired revocation state = %v, %v; want not revoked", revoked, err)
	}
}

func TestSessionRevocationIsRetainedUntilSessionExpiry(t *testing.T) {
	if err := InitDB(filepath.Join(t.TempDir(), "long-session-revocation.db")); err != nil {
		t.Fatal(err)
	}
	db := GetDB()
	now := time.Now().Unix()
	sessionExpiresAt := now + 90*24*60*60
	identity := "id:long-lived-session"
	if err := RevokeSessionUntil(db, identity, sessionExpiresAt); err != nil {
		t.Fatal(err)
	}
	if err := pruneExpiredSessionRevocations(db, now+sessionCookieMaxAgeSeconds+sessionRevocationGraceSeconds+1); err != nil {
		t.Fatal(err)
	}
	var count int64
	key := sessionRevocationKey(identity)
	if err := db.Model(&model.Setting{}).Where("key = ?", key).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("revocation was pruned before the configured session expired")
	}
	if err := pruneExpiredSessionRevocations(db, sessionExpiresAt+sessionRevocationGraceSeconds+1); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Setting{}).Where("key = ?", key).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("expired session revocation was not pruned")
	}
}

func TestReadSessionState(t *testing.T) {
	if err := InitDB(filepath.Join(t.TempDir(), "session-state.db")); err != nil {
		t.Fatal(err)
	}
	db := GetDB()
	epoch, revoked, err := ReadSessionState(db, "id:test")
	if err != nil || epoch != InitialAuthSessionEpoch || revoked {
		t.Fatalf("initial state epoch=%d revoked=%v err=%v", epoch, revoked, err)
	}
	if err := RevokeSession(db, "id:test"); err != nil {
		t.Fatal(err)
	}
	epoch, revoked, err = ReadSessionState(db, "id:test")
	if err != nil || epoch != InitialAuthSessionEpoch || !revoked {
		t.Fatalf("revoked state epoch=%d revoked=%v err=%v", epoch, revoked, err)
	}
	rollback := errors.New("rollback")
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := RotateAuthSessionEpoch(tx); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("expected rollback: %v", err)
	}
	epoch, revoked, err = ReadSessionState(db, "id:test")
	if err != nil || epoch != InitialAuthSessionEpoch || !revoked {
		t.Fatalf("rollback state epoch=%d revoked=%v err=%v", epoch, revoked, err)
	}
	if err := db.Transaction(RotateAuthSessionEpoch); err != nil {
		t.Fatal(err)
	}
	epoch, revoked, err = ReadSessionState(db, "id:test")
	if err != nil || epoch != InitialAuthSessionEpoch+1 || revoked {
		t.Fatalf("rotated state epoch=%d revoked=%v err=%v", epoch, revoked, err)
	}
	if _, _, err := ReadSessionState(nil, "id:test"); err == nil {
		t.Fatal("missing database should fail closed")
	}
}
