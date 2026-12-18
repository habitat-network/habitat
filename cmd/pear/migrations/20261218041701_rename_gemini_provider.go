package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
	"gorm.io/gorm"
)

func init() {
	goose.AddMigrationContext(upRenameGeminiProvider, downRenameGeminiProvider)
}

// upRenameGeminiProvider moves Gemini API key connections from the provider
// ID google.com to ai.google.dev, so stored LLM keys keep working now that the
// Google products have IDs of their own. Role policies and tokens naming
// google.com are not rewritten: google.com is no longer a provider, so they
// grant nothing. It is safe to run again.
func upRenameGeminiProvider(ctx context.Context, tx *sql.Tx) error {
	return renameInMigration(ctx, tx, "google.com", "ai.google.dev")
}

// downRenameGeminiProvider moves them back, for the code that named Gemini
// google.com.
func downRenameGeminiProvider(ctx context.Context, tx *sql.Tx) error {
	return renameInMigration(ctx, tx, "ai.google.dev", "google.com")
}

// renameInMigration runs renameProvider on the migration's transaction. Like
// the other Go migrations it does nothing outside Run, and it also does
// nothing on a database with no connections table (goose runs every
// registered Go migration, also on databases built only for a test).
func renameInMigration(ctx context.Context, tx *sql.Tx, from, to string) error {
	// As in upGrantBuiltinMethods: fgastore's provider has no pear context.
	if _, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext); !ok {
		return nil
	}
	mc, err := GetPearMigrationContext(ctx, tx)
	if err != nil {
		return err
	}
	if !mc.DB.Migrator().HasTable("credential_connections") {
		return nil
	}
	return renameProvider(ctx, mc.DB, from, to)
}

// renameProvider moves the connections of provider from to provider to.
func renameProvider(ctx context.Context, db *gorm.DB, from, to string) error {
	err := db.WithContext(ctx).Exec(
		`UPDATE credential_connections SET provider = ? WHERE provider = ?`, to, from,
	).Error
	if err != nil {
		return fmt.Errorf("rename provider %s to %s: %w", from, to, err)
	}
	return nil
}
