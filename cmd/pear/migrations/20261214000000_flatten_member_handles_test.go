package migrations

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFlattenMemberHandlesSqlite(t *testing.T) {
	sqlDB := newSQLite(t)
	ctx := context.Background()
	_, err := sqlDB.ExecContext(ctx, `CREATE TABLE idents (
		handle TEXT PRIMARY KEY, opaque_id TEXT, updated_at DATETIME)`)
	require.NoError(t, err)
	_, err = sqlDB.ExecContext(ctx, `INSERT INTO idents (handle, opaque_id) VALUES
		('acme', 'org001'),
		('alice.acme', 'mem001'),
		('bob-acme', 'mem002'),
		('bob.acme', 'mem003')`)
	require.NoError(t, err)

	requireInTx(t, sqlDB, upFlattenMemberHandles)
	// Running it again changes nothing.
	requireInTx(t, sqlDB, upFlattenMemberHandles)

	handles := map[string]string{}
	rows, err := sqlDB.QueryContext(ctx, `SELECT opaque_id, handle FROM idents`)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	for rows.Next() {
		var id, handle string
		require.NoError(t, rows.Scan(&id, &handle))
		handles[id] = handle
	}
	require.NoError(t, rows.Err())
	require.Equal(t, map[string]string{
		// an org's handle is left alone
		"org001": "acme",
		"mem001": "alice-acme",
		"mem002": "bob-acme",
		// its flattened handle is taken, so it keeps the one it has
		"mem003": "bob.acme",
	}, handles)
}
