package migrations_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
)

// migrationBackfill is the data a migration moves once its tables exist, from
// its first INSERT on, read from the file so the test runs it as written.
func migrationBackfill(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	up, _, found := strings.Cut(string(raw), "-- +goose Down")
	require.True(t, found, "no Down section in %s", path)
	at := strings.Index(up, "INSERT INTO")
	require.GreaterOrEqual(t, at, 0, "no backfill in %s", path)
	return up[at:]
}

// The oplog starts with what the records table kept: each record's latest
// write, a delete for a deleted record, and nothing for a deleted space.
func TestSpaceOpsBackfillOnSQLite(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	restoreEventColumns(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	insert := func(skey, rkey, rev, cid, prev string, deletedAt *time.Time) {
		t.Helper()
		require.NoError(t, db.Exec(`INSERT INTO space_records
			(space_owner, space_type, space_skey, repo, collection, rkey, rev, cid, prev_cid,
				value_json, updated_at, deleted_at)
			VALUES ('did:plc:org', 'network.habitat.group', ?, 'did:plc:alice',
				'network.habitat.note', ?, ?, ?, ?, '{}', ?, ?)`,
			skey, rkey, rev, cid, prev, now, deletedAt).Error)
	}
	later := now.Add(time.Minute)
	// A created record, an updated one, and a deleted one.
	insert("kept", "a", "3aaaaaaaaaa22", "cid-a", "", nil)
	insert("kept", "b", "3aaaaaaaaab22", "cid-b2", "cid-b1", nil)
	insert("kept", "c", "3aaaaaaaaac22", "cid-c", "cid-c", &later)
	// A record of a space deleted since.
	insert("gone", "a", "3aaaaaaaaad22", "cid-d", "", &now)
	require.NoError(t, db.Exec(
		`INSERT INTO deleted_spaces (owner, type, skey, deleted_at)
		VALUES ('did:plc:org', 'network.habitat.group', 'gone', ?)`, now).Error)

	require.NoError(t, db.Exec(
		migrationBackfill(t, "sqlite/20261208051643_space_ops.sql")).Error)

	type op struct {
		SpaceSkey string
		Rev       string
		Idx       int
		Rkey      string
		Cid       string
		Prev      string
	}
	var ops []op
	require.NoError(t, db.Raw(
		`SELECT space_skey, rev, idx, rkey, cid, prev FROM space_ops ORDER BY rev`,
	).Scan(&ops).Error)
	require.Equal(t, []op{
		{SpaceSkey: "kept", Rev: "3aaaaaaaaaa22", Rkey: "a", Cid: "cid-a"},
		{SpaceSkey: "kept", Rev: "3aaaaaaaaab22", Rkey: "b", Cid: "cid-b2", Prev: "cid-b1"},
		{SpaceSkey: "kept", Rev: "3aaaaaaaaac22", Rkey: "c", Prev: "cid-c"},
	}, ops)
}
