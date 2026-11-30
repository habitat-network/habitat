package migrations

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBackfillSpacePolicySqlite(t *testing.T) {
	sqlDB := newSQLite(t)
	ctx := context.Background()
	_, err := sqlDB.ExecContext(ctx,
		"CREATE TABLE spaces (owner TEXT, type TEXT, skey TEXT, policy BLOB)")
	require.NoError(t, err)
	const member = `{"$type":"com.atproto.memberspace.policy"}`
	for skey, policy := range map[string]any{"null": nil, "empty": []byte{}, "kept": []byte(member)} {
		_, err := sqlDB.ExecContext(
			ctx,
			"INSERT INTO spaces (owner, type, skey, policy) VALUES ('did:plc:o', 'com.example.t', ?, ?)",
			skey,
			policy,
		)
		require.NoError(t, err)
	}

	raw, err := os.ReadFile("sqlite/20261129233000_backfill_space_policy.sql")
	require.NoError(t, err)
	up, _, ok := strings.Cut(string(raw), "-- +goose Down")
	require.True(t, ok)
	for range 2 { // running it again changes nothing
		_, err = sqlDB.ExecContext(ctx, up)
		require.NoError(t, err)
	}

	rows, err := sqlDB.QueryContext(ctx, "SELECT skey, policy FROM spaces")
	require.NoError(t, err)
	got := map[string]string{}
	for rows.Next() {
		var skey string
		var policy []byte
		require.NoError(t, rows.Scan(&skey, &policy))
		got[skey] = string(policy)
	}
	require.NoError(t, rows.Err())
	require.NoError(t, rows.Close())
	const relation = `{"$type":"network.habitat.relationspace.policy"}`
	require.Equal(t, map[string]string{"null": relation, "empty": relation, "kept": member}, got)
}
