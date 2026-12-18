package migrations

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
)

// On Postgres OpenFGA's tables sit beside pear's; dropping them leaves pear's
// alone, and a second run finds nothing to drop.
func TestDropLegacyFGAPostgres(t *testing.T) {
	ctx := t.Context()
	d := keyvaltest.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	seedLegacyFGA(t, d, nil)
	for _, table := range []string{"authorization_model", "assertion", "changelog"} {
		require.NoError(t, d.Exec(`CREATE TABLE `+table+` (id TEXT)`).Error)
	}
	require.NoError(t, d.Exec(`CREATE TABLE fga_goose_db_version (id SERIAL)`).Error)

	require.NoError(t, DropLegacyFGA(ctx, "postgres://example/pear", d))
	for _, table := range []string{
		"tuple", "authorization_model", "store", "assertion", "changelog", "fga_goose_db_version",
	} {
		require.False(t, d.Migrator().HasTable(table), table)
	}
	require.True(t, d.Migrator().HasTable("spaces"))
	require.True(t, d.Migrator().HasTable("goose_db_version"))

	require.NoError(t, DropLegacyFGA(ctx, "postgres://example/pear", d))
}

// On SQLite OpenFGA kept its own file beside pear's database; dropping removes
// it, and a second run finds nothing to remove.
func TestDropLegacyFGASqlite(t *testing.T) {
	ctx := t.Context()
	main := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: main}))
	path := filepath.Join(t.TempDir(), "pear.db")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	require.NoError(t, os.WriteFile(path+".fga.db", nil, 0o600))

	require.NoError(t, DropLegacyFGA(ctx, "sqlite://"+path, main))
	require.NoFileExists(t, path+".fga.db")
	require.FileExists(t, path)

	require.NoError(t, DropLegacyFGA(ctx, "sqlite://"+path, main))
}

// Until pear has migrated past completing the member lists, OpenFGA's tuples
// are the only copy of some members: the drop refuses and deletes nothing.
func TestDropLegacyFGARefusesBeforeMemberListsComplete(t *testing.T) {
	ctx := t.Context()

	pg := keyvaltest.NewDB(t)
	seedLegacyFGA(t, pg, nil)
	require.ErrorIs(t, DropLegacyFGA(ctx, "postgres://example/pear", pg), ErrLegacyFGAStillNeeded)
	require.True(t, pg.Migrator().HasTable("tuple"))

	main := db_testutil.NewDB(t)
	path := filepath.Join(t.TempDir(), "pear.db")
	require.NoError(t, os.WriteFile(path+".fga.db", nil, 0o600))
	require.ErrorIs(t, DropLegacyFGA(ctx, "sqlite://"+path, main), ErrLegacyFGAStillNeeded)
	require.FileExists(t, path+".fga.db")
}
