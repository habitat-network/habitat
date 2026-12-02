package migrations

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacecommit"
)

func TestSplitSpaceRepoHeadsSqlite(t *testing.T) {
	sqlDB := newSQLite(t)
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE TABLE space_repos (space_owner TEXT, space_type TEXT, space_skey TEXT, repo TEXT,
			hash BLOB, rev TEXT, space_rev TEXT, remote NUMERIC, removed NUMERIC,
			updated_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE space_repo_heads (space_owner TEXT, space_type TEXT, space_skey TEXT, repo TEXT,
			hash BLOB, rev TEXT, updated_at DATETIME,
			PRIMARY KEY (space_owner, space_type, space_skey, repo))`,
	} {
		_, err := sqlDB.ExecContext(ctx, stmt)
		require.NoError(t, err)
	}

	var h spacecommit.LtHash
	h.Add("element")
	_, err := sqlDB.ExecContext(ctx, `INSERT INTO space_repos
		(space_owner, space_type, space_skey, repo, hash, rev, remote) VALUES
		('o', 't', 'k', 'local', ?, 'r1', 0), ('o', 't', 'k', 'remote', ?, 'r2', 1)`,
		h.State(), []byte("digest"))
	require.NoError(t, err)

	requireInTx(t, sqlDB, upSplitSpaceRepoHeads)

	var head []byte
	require.NoError(t, sqlDB.QueryRowContext(ctx,
		`SELECT hash FROM space_repo_heads WHERE repo = 'local'`).Scan(&head))
	require.Equal(t, h.State(), head)
	var n int
	require.NoError(t, sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM space_repo_heads WHERE repo = 'remote'`).Scan(&n))
	require.Zero(t, n)

	var digest []byte
	require.NoError(t, sqlDB.QueryRowContext(ctx,
		`SELECT hash FROM space_repos WHERE repo = 'local'`).Scan(&digest))
	require.Equal(t, h.Sum(), digest)
	require.NoError(t, sqlDB.QueryRowContext(ctx,
		`SELECT hash FROM space_repos WHERE repo = 'remote'`).Scan(&digest))
	require.Equal(t, []byte("digest"), digest)
}
