package fgastore

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/openfga/openfga/pkg/storage/sqlite"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// globalMigrationRan records whether the globally registered Go migration
// below ran. pear's migrations register globally the same way.
var globalMigrationRan bool

func init() {
	goose.AddNamedMigrationContext(
		"20991231000000_not_fga.go",
		func(context.Context, *sql.Tx) error {
			globalMigrationRan = true
			return nil
		},
		nil,
	)
}

func TestMigrationsIgnoreGlobalGoMigrations(t *testing.T) {
	globalMigrationRan = false
	newTestSQLite(t)
	require.False(t, globalMigrationRan,
		"FGA's provider must not apply another package's Go migrations")
}

func TestMigrationsToleratePearVersionsInFGATable(t *testing.T) {
	// Databases from before global Go migrations were excluded have pear's
	// versions recorded in fga_goose_db_version, above OpenFGA's own. Remove
	// one of OpenFGA's to stand in for a migration a later OpenFGA adds.
	path := filepath.Join(t.TempDir(), "fga.db")
	f, err := NewSQLite(t.Context(), path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	uri, err := sqlite.PrepareDSN(path)
	require.NoError(t, err)
	db, err := goose.OpenDBWithDriver("sqlite", uri)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO fga_goose_db_version
		(version_id, is_applied) VALUES (20261202030000, true)`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(),
		`DELETE FROM fga_goose_db_version WHERE version_id = 6`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `DROP INDEX IF EXISTS idx_store_ulid`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	f, err = NewSQLite(t.Context(), path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}
