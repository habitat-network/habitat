package migrations_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
)

// The repo update outbox moved to River jobs, so its table is dropped; the
// down migration brings it back.
func TestDropSpaceRepoUpdatesMigrationOnSQLite(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	require.False(t, db.Migrator().HasTable("space_repo_updates"))
	down := strings.Join(
		downSection(t, "sqlite/20261207203311_drop_space_repo_updates.sql"), ";\n",
	)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return tx.Exec(down).Error }))
	require.True(t, db.Migrator().HasTable("space_repo_updates"))
}
