package service

import (
	"context"
	"errors"
	"net/url"

	"github.com/CatMsg/NovaPanel/database/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// ValidateRestoreSnapshotConfig builds the panel's complete sing-box config
// from an isolated SQLite snapshot and parses it without starting the core.
func ValidateRestoreSnapshotConfig(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := gorm.Open(sqlite.Open(dsn.String()), &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		return err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	db = db.WithContext(ctx)

	var settingsCount int64
	if err := db.Model(&model.Setting{}).Count(&settingsCount).Error; err != nil {
		return err
	}
	if settingsCount == 0 {
		return errors.New("restore snapshot has no settings")
	}
	rawConfig, err := (&ConfigService{}).getConfig(db, "")
	if err != nil {
		return err
	}
	return validateRuntimeConfig(*rawConfig)
}
