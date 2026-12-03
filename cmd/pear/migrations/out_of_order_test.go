package migrations

import (
	"context"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	tc "github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/spacecommit"
)

// TestRunAppliesMigrationsMergedOutOfOrderPostgres replays production as of
// 2026-12-02: 20261202030000 had deployed before #1695 and #1690 merged with
// older versions. Run must apply those instead of failing pear's startup, and
// the repo heads split must still see the pre-split space_repos rows.
func TestRunAppliesMigrationsMergedOutOfOrderPostgres(t *testing.T) {
	ctx := context.Background()
	container, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("pear"),
		postgres.WithUsername("pear"),
		postgres.WithPassword("pear"),
		tc.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
		),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	connStr, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	gormDB, err := db.New(connStr)
	require.NoError(t, err)
	sqlDB, err := gormDB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	const deployed = 20261202030000
	missing := map[int64]bool{
		20261201212931: true, // #1695
		20261201220000: true, // #1690
		20261201220100: true, // #1690
		20261201220200: true, // #1690
	}
	sqlMigrations, err := dialectMigrations(db.Postgres)
	require.NoError(t, err)
	all, err := goose.NewProvider(goose.DialectPostgres, sqlDB, sqlMigrations)
	require.NoError(t, err)
	// Replay what had deployed: the SQL migrations up to deployed, and the Go
	// ones marked applied without running (they only backfill data, and this
	// database starts empty). Excluding versions only filters SQL files, so
	// the global Go migrations are swapped for no-ops here.
	var exclude []int64
	var goApplied []*goose.Migration
	for _, source := range all.ListSources() {
		switch {
		case source.Version > deployed || missing[source.Version]:
			exclude = append(exclude, source.Version)
		case source.Type == goose.TypeGo:
			goApplied = append(goApplied,
				goose.NewGoMigration(source.Version, &goose.GoFunc{}, &goose.GoFunc{}))
		}
	}
	for v := range missing {
		require.Contains(t, exclude, v, "migration %d no longer exists", v)
	}
	prod, err := goose.NewProvider(goose.DialectPostgres, sqlDB, sqlMigrations,
		goose.WithExcludeVersions(exclude),
		goose.WithDisableGlobalRegistry(true),
		goose.WithGoMigrations(goApplied...))
	require.NoError(t, err)
	_, err = prod.Up(ctx)
	require.NoError(t, err)

	var h spacecommit.LtHash
	h.Add("element")
	_, err = sqlDB.ExecContext(ctx, `INSERT INTO space_repos
		(space_owner, space_type, space_skey, repo, hash, rev, remote) VALUES
		('o', 't', 'k', 'local', $1, 'r1', false)`, h.State())
	require.NoError(t, err)

	require.NoError(t, Run(ctx, PearMigrationContext{DB: gormDB}))

	for v := range missing {
		var applied bool
		require.NoError(t, sqlDB.QueryRowContext(ctx,
			`SELECT is_applied FROM goose_db_version WHERE version_id = $1`, v).Scan(&applied))
		require.True(t, applied, "migration %d", v)
	}
	var head []byte
	require.NoError(t, sqlDB.QueryRowContext(ctx,
		`SELECT hash FROM space_repo_heads WHERE repo = 'local'`).Scan(&head))
	require.Equal(t, h.State(), head)
	var digest []byte
	require.NoError(t, sqlDB.QueryRowContext(ctx,
		`SELECT hash FROM space_repos WHERE repo = 'local'`).Scan(&digest))
	require.Equal(t, h.Sum(), digest)
}
