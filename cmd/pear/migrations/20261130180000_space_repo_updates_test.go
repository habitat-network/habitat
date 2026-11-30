package migrations_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
)

func TestSpaceRepoUpdatesMigrationOnSQLite(t *testing.T) {
	// Use the same Goose migrations as Pear, not just GORM AutoMigrate.
	db := pear_testutil.NewPearDB(t)
	require.True(t, db.Migrator().HasTable("space_repo_updates"))
	down := strings.Join(downSection(t, "sqlite/20261130180000_space_repo_updates.sql"), ";\n")
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return tx.Exec(down).Error }))
	require.False(t, db.Migrator().HasTable("space_repo_updates"))
}
