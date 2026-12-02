package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/cmd/pear/migrations"
	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
)

// TestMigrationsRunAppliesSchema is a smoke test on the entry point the server
// calls, so a broken migration file fails here rather than at pear startup.
func TestMigrationsRunAppliesSchema(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	// Already applied by NewPearDB, so re-running is a no-op rather than an error.
	require.NoError(t, migrations.Run(
		t.Context(), migrations.PearMigrationContext{DB: db},
	))
}
