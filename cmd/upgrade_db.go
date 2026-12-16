package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/CatMsg/NovaPanel/database"
	"github.com/CatMsg/NovaPanel/service"
)

func upgradeRuntimeDatabase(path string) error {
	applied, err := database.MigrateSupportedRuntimeColumns(path)
	if err != nil {
		return err
	}
	if applied {
		fmt.Println("Applied supported runtime columns")
	}
	optionalTLSApplied, err := database.MigrateOptionalTLSReferences(path)
	if err != nil {
		return err
	}
	if optionalTLSApplied {
		fmt.Println("Applied optional TLS reference migration")
	}
	if _, err := os.Lstat(path); err == nil {
		if err := database.OpenDB(path); err != nil {
			return fmt.Errorf("open database for MASQUE identity migration: %w", err)
		}
		migrationErr := service.MigrateLegacyMasqueTLSInbounds(database.GetDB())
		closeErr := database.CloseDB()
		if err := errors.Join(migrationErr, closeErr); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect database for MASQUE identity migration: %w", err)
	}
	return checkRuntimeDatabase(path)
}
