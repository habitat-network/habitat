package migrations_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
)

// The event log moves into its table with every event at the seq it had, so
// a subscriber's cursor means the same before and after.
func TestSpaceEventsBackfillOnSQLite(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	restoreEventColumns(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	later := now.Add(time.Minute)
	record := func(table, skey, rkey, cid, prev string, seq int, deletedAt *time.Time) {
		t.Helper()
		value := "value_json"
		if table == "space_remote_records" {
			value = "value"
		}
		require.NoError(t, db.Exec(`INSERT INTO `+table+`
			(space_owner, space_type, space_skey, repo, collection, rkey, rev, cid, prev_cid,
				seq, `+value+`, updated_at, deleted_at)
			VALUES ('did:plc:org', 'network.habitat.group', ?, 'did:plc:alice',
				'network.habitat.note', ?, '3aaaaaaaaaa22', ?, ?, ?, '{}', ?, ?)`,
			skey, rkey, cid, prev, seq, now, deletedAt).Error)
	}
	// A created record, an updated one, a deleted one and one not sequenced
	// yet.
	record("space_records", "kept", "a", "cid-a", "", 1, nil)
	record("space_records", "kept", "b", "cid-b2", "cid-b1", 2, nil)
	record("space_records", "kept", "c", "cid-c", "cid-c", 3, &later)
	record("space_records", "kept", "d", "cid-d", "", 0, nil)
	// A record fetched from an external writer.
	record("space_remote_records", "kept", "x", "cid-x", "", 4, nil)
	// A deleted space: its deletion is its only event.
	record("space_records", "gone", "a", "cid-e", "", 5, &now)
	require.NoError(t, db.Exec(
		`INSERT INTO deleted_spaces (owner, type, skey, deleted_at, seq)
		VALUES ('did:plc:org', 'network.habitat.group', 'gone', ?, 6)`, now).Error)

	require.NoError(t, db.Exec(
		migrationBackfill(t, "sqlite/20261208053827_space_events.sql")).Error)

	type event struct {
		Seq       int
		Kind      string
		SpaceSkey string
		Rkey      string
		Operation string
		Cid       string
	}
	var events []event
	require.NoError(t, db.Raw(
		`SELECT seq, kind, space_skey, rkey, operation, cid FROM space_events ORDER BY seq`,
	).Scan(&events).Error)
	require.Equal(t, []event{
		{Seq: 0, Kind: "commit", SpaceSkey: "kept", Rkey: "d", Operation: "create", Cid: "cid-d"},
		{Seq: 1, Kind: "commit", SpaceSkey: "kept", Rkey: "a", Operation: "create", Cid: "cid-a"},
		{Seq: 2, Kind: "commit", SpaceSkey: "kept", Rkey: "b", Operation: "update", Cid: "cid-b2"},
		{Seq: 3, Kind: "commit", SpaceSkey: "kept", Rkey: "c", Operation: "delete"},
		{
			Seq:       4,
			Kind:      "remote_commit",
			SpaceSkey: "kept",
			Rkey:      "x",
			Operation: "create",
			Cid:       "cid-x",
		},
		{Seq: 6, Kind: "space_deleted", SpaceSkey: "gone"},
	}, events)
}
