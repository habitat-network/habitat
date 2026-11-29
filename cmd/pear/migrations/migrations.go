// Package migrations applies pear's database migrations: the schema migrations
// Atlas generates into this package's postgres and sqlite directories, and the
// Go data migrations in this package. See README.md.
package migrations

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/pressly/goose/v3"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/spaces"
)

// schemaMigrations holds the SQL migrations Atlas generates from [Models], one
// directory per dialect. Do not edit them by hand without rehashing (moon run
// pear:migration-hash).
//
//go:embed postgres/*.sql sqlite/*.sql
var schemaMigrations embed.FS

// PearMigrationContext holds the transaction-bound database and store Go
// migrations can use. Obtain it with [GetPearMigrationContext].
type PearMigrationContext struct {
	// DB is pear's database.
	DB *gorm.DB
	// Spaces does not emit live notifications. A store operation can finish
	// before Goose commits the migration.
	Spaces spaces.Store
}

type pearMigrationContextKey struct{}

// GetPearMigrationContext binds the database passed to [Run] to tx, the Goose
// callback transaction. Both DB and Spaces commit or roll back with it.
func GetPearMigrationContext(ctx context.Context, tx *sql.Tx) (PearMigrationContext, error) {
	database, ok := ctx.Value(pearMigrationContextKey{}).(*gorm.DB)
	if !ok {
		return PearMigrationContext{}, errors.New(
			"no pear migration context; migrations must run with Run",
		)
	}
	gormTx, err := db.WrapTx(database, tx)
	if err != nil {
		return PearMigrationContext{}, err
	}
	store, err := spaces.NewStore(gormTx, spaces.Notifiers{})
	if err != nil {
		return PearMigrationContext{}, fmt.Errorf("create migration spaces store: %w", err)
	}
	return PearMigrationContext{DB: gormTx, Spaces: store}, nil
}

// Run applies all of pear's pending migrations to database in version order.
// Go migrations register with goose.AddMigrationContext and obtain their
// transaction-bound context with [GetPearMigrationContext].
func Run(ctx context.Context, database *gorm.DB) error {
	return run(ctx, database)
}

func run(ctx context.Context, database *gorm.DB, additional ...*goose.Migration) error {
	sqlMigrations, err := dialectMigrations(db.DialectOf(database))
	if err != nil {
		return fmt.Errorf("load schema migrations: %w", err)
	}
	return db.Up(
		context.WithValue(ctx, pearMigrationContextKey{}, database),
		database,
		sqlMigrations,
		additional...)
}

// dialectMigrations returns the schema migrations for dialect.
func dialectMigrations(dialect db.Dialect) (fs.FS, error) {
	switch dialect {
	case db.Postgres:
		return fs.Sub(schemaMigrations, "postgres")
	case db.Sqlite:
		return fs.Sub(schemaMigrations, "sqlite")
	default:
		return nil, fmt.Errorf("unsupported dialect: %q", dialect)
	}
}
