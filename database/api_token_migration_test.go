package database

import (
	"path/filepath"
	"testing"

	"github.com/CatMsg/NovaPanel/database/model"
	"github.com/CatMsg/NovaPanel/security"
)

func TestInitDBHashesLegacyAPITokensIdempotently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-api-tokens.db")
	if err := InitDB(path); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })

	var admin model.User
	if err := GetDB().Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatalf("load seeded admin: %v", err)
	}
	const legacySecret = "legacy-api-bearer-secret"
	legacy := model.Tokens{Token: legacySecret, UserId: admin.Id}
	if err := GetDB().Create(&legacy).Error; err != nil {
		t.Fatalf("seed legacy token: %v", err)
	}
	if err := CloseDB(); err != nil {
		t.Fatalf("close before migration: %v", err)
	}

	if err := InitDB(path); err != nil {
		t.Fatalf("migrate legacy token on database initialization: %v", err)
	}
	var migrated model.Tokens
	if err := GetDB().First(&migrated, legacy.Id).Error; err != nil {
		t.Fatalf("load migrated token: %v", err)
	}
	if migrated.Token == legacySecret || !security.IsHashedAPIToken(migrated.Token) || !security.VerifyAPIToken(migrated.Token, legacySecret) {
		t.Fatalf("legacy token was not migrated compatibly: %q", migrated.Token)
	}
	firstDigest := migrated.Token
	if err := CloseDB(); err != nil {
		t.Fatalf("close after first migration: %v", err)
	}
	if err := InitDB(path); err != nil {
		t.Fatalf("reopen migrated database: %v", err)
	}
	if err := GetDB().First(&migrated, legacy.Id).Error; err != nil {
		t.Fatalf("load token after second initialization: %v", err)
	}
	if migrated.Token != firstDigest {
		t.Fatalf("migration was not idempotent: first=%q second=%q", firstDigest, migrated.Token)
	}
}
