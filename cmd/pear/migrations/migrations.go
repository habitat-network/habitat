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
	"github.com/habitat-network/habitat/internal/access"
	"io/fs"

	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// schemaMigrations holds the SQL migrations Atlas generates from [Models], one
// directory per dialect. Do not edit them by hand without rehashing (moon run
// pear:migration-hash).
//
//go:embed postgres/*.sql sqlite/*.sql
var schemaMigrations embed.FS

// PearMigrationContext holds the pear components Go migrations can use. pear
// builds them before running migrations, so migrations don't construct their
// own. [Run] puts it on the context goose passes to each Go migration, which
// reads it back with [GetPearMigrationContext].
type PearMigrationContext struct {
	// DB is pear's database.
	DB *gorm.DB
	// Spaces is nil where no spaces store has been built, such as in tests
	// that only need the schema, so migrations that use it must not run there.
	Spaces *spaces.Store
	// Relations returns pear's relationship store scoped to a transaction. It
	// is nil wherever Spaces is. (A function, since the perms package's tests
	// build their databases through this package.)
	Relations func(tx *gorm.DB) Relations
	// Access rebuilds the access tables. It is nil wherever Spaces is.
	Access *access.Projector
}

// Relations is the part of pear's relationship store that migrations use.
type Relations interface {
	// RevokeSpaceRole removes the spaceRelation granting subject's
	// subjectRole holders a role on object.
	RevokeSpaceRole(
		ctx context.Context,
		subject habitat_syntax.SpaceURI,
		subjectRole habitat_syntax.SpaceRole,
		object habitat_syntax.SpaceURI,
	) error
	// UnsafeRevokeAllSpaceRoles removes every grant on space, for a space
	// being deleted.
	UnsafeRevokeAllSpaceRoles(ctx context.Context, space habitat_syntax.SpaceURI) error
}

type pearMigrationContextKey struct{}

// GetPearMigrationContext returns the [PearMigrationContext] that [Run] put on
// ctx, scoped to tx, the migration's transaction: DB and every component that
// supports WithTx run their statements on tx, so they commit or roll back with
// the migration.
func GetPearMigrationContext(ctx context.Context, tx *sql.Tx) (PearMigrationContext, error) {
	mc, ok := ctx.Value(pearMigrationContextKey{}).(PearMigrationContext)
	if !ok {
		return PearMigrationContext{}, errors.New(
			"no pear migration context; migrations must run with Run",
		)
	}
	gormTx, err := db.WrapTx(mc.DB, tx)
	if err != nil {
		return PearMigrationContext{}, err
	}
	scoped := PearMigrationContext{DB: gormTx}
	if mc.Spaces != nil {
		scoped.Spaces = mc.Spaces.WithTx(gormTx)
	}
	if mc.Relations != nil {
		relations := mc.Relations(gormTx)
		scoped.Relations = func(*gorm.DB) Relations { return relations }
	}
	scoped.Access = mc.Access
	return scoped, nil
}

// Run applies all of pear's pending migrations to mc.DB, in version order. Go
// migrations register themselves with goose.AddMigrationContext and get mc
// from their context with [GetPearMigrationContext]. River's job tables come
// first, migrated by River itself to the version pear is built with: a Go
// migration that writes records dispatches space events, which insert jobs.
func Run(ctx context.Context, mc PearMigrationContext) error {
	sqlMigrations, err := dialectMigrations(db.DialectOf(mc.DB))
	if err != nil {
		return fmt.Errorf("load schema migrations: %w", err)
	}
	if err := jobs.Migrate(ctx, mc.DB); err != nil {
		return err
	}
	gooseCtx := context.WithValue(ctx, pearMigrationContextKey{}, mc)
	return db.Up(gooseCtx, mc.DB, sqlMigrations)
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
