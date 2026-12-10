package migrations_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
)

// restoreEventColumns puts back the columns migration 20261208061635
// dropped, for the tests of the migrations that read them.
func restoreEventColumns(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, stmt := range []string{
		`ALTER TABLE space_records ADD COLUMN prev_cid text`,
		`ALTER TABLE space_records ADD COLUMN seq integer NOT NULL DEFAULT 0`,
		`ALTER TABLE space_records ADD COLUMN deleted_at datetime`,
		`ALTER TABLE space_remote_records ADD COLUMN prev_cid text`,
		`ALTER TABLE space_remote_records ADD COLUMN seq integer NOT NULL DEFAULT 0`,
		`ALTER TABLE space_remote_records ADD COLUMN deleted_at datetime`,
		`ALTER TABLE deleted_spaces ADD COLUMN seq integer NOT NULL DEFAULT 0`,
	} {
		require.NoError(t, db.Exec(stmt).Error)
	}
}

// What a host from before the logs wrote while it was being replaced is
// brought into them, and the record tables are left with current state only.
func TestSpaceRecordsCurrentStateOnSQLite(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	restoreEventColumns(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	// Each write has its own rev, as the old host's did.
	const (
		revA  = "3aaaaaaaaaa22"
		revB  = "3aaaaaaaaab22"
		revD  = "3aaaaaaaaad22"
		revX  = "3aaaaaaaaax22"
		revE  = "3aaaaaaaaae22"
		revB2 = "3bbbbbbbbbb22"
		revC  = "3bbbbbbbbbc22"
		revD2 = "3bbbbbbbbbd22"
		revX2 = "3bbbbbbbbbx22"
	)
	record := func(table, skey, rkey, rev, cid, prev string, deletedAt *time.Time) {
		t.Helper()
		value := "value_json"
		if table == "space_remote_records" {
			value = "value"
		}
		require.NoError(t, db.Exec(`INSERT INTO `+table+`
			(space_owner, space_type, space_skey, repo, collection, rkey, rev, cid, prev_cid,
				`+value+`, updated_at, deleted_at)
			VALUES ('did:plc:org', 'network.habitat.group', ?, 'did:plc:alice',
				'network.habitat.note', ?, ?, ?, ?, '{}', ?, ?)`,
			skey, rkey, rev, cid, prev, now, deletedAt).Error)
	}
	logged := func(kind, skey, rkey, rev, operation, cid string, seq int) {
		t.Helper()
		require.NoError(t, db.Exec(`INSERT INTO space_events
			(space_owner, space_type, space_skey, kind, repo, collection, rkey, seq, rev, idx,
				operation, cid, time)
			VALUES ('did:plc:org', 'network.habitat.group', ?, ?, 'did:plc:alice',
				'network.habitat.note', ?, ?, ?, 0, ?, ?, ?)`,
			skey, kind, rkey, seq, rev, operation, cid, now).Error)
		if kind != "commit" {
			return
		}
		require.NoError(t, db.Exec(`INSERT INTO space_ops
			(space_owner, space_type, space_skey, repo, rev, idx, collection, rkey, cid, prev,
				created_at)
			VALUES ('did:plc:org', 'network.habitat.group', ?, 'did:plc:alice', ?, 0,
				'network.habitat.note', ?, ?, '', ?)`,
			skey, rev, rkey, cid, now).Error)
	}

	// Written by the new host: in both logs already, and left alone.
	record("space_records", "kept", "a", revA, "cid-a", "", nil)
	logged("commit", "kept", "a", revA, "create", "cid-a", 1)
	// Updated by the old host since: its op and a new event are missing.
	record("space_records", "kept", "b", revB2, "cid-b2", "cid-b1", nil)
	logged("commit", "kept", "b", revB, "create", "cid-b1", 2)
	// Created by the old host: in neither log.
	record("space_records", "kept", "c", revC, "cid-c", "", nil)
	// Soft-deleted by the old host.
	record("space_records", "kept", "d", revD2, "cid-d", "cid-d", &now)
	logged("commit", "kept", "d", revD, "create", "cid-d", 3)
	// An external writer's record the old host fetched and then deleted.
	record("space_remote_records", "kept", "x", revX2, "cid-x", "cid-x", &now)
	logged("remote_commit", "kept", "x", revX, "create", "cid-x", 4)
	// A space the old host deleted, leaving a record and its event behind.
	record("space_records", "gone", "a", revE, "cid-e", "", nil)
	logged("commit", "gone", "a", revE, "create", "cid-e", 5)
	require.NoError(t, db.Exec(
		`INSERT INTO deleted_spaces (owner, type, skey, deleted_at)
		VALUES ('did:plc:org', 'network.habitat.group', 'gone', ?)`, now).Error)

	raw, err := os.ReadFile("sqlite/20261208061635_space_records_current_state.sql")
	require.NoError(t, err)
	up, _, found := strings.Cut(string(raw), "-- +goose Down")
	require.True(t, found)
	require.NoError(t, db.Exec(up).Error)

	type event struct {
		Seq       int
		Kind      string
		SpaceSkey string
		Rkey      string
		Rev       string
		Operation string
		Cid       string
	}
	var events []event
	require.NoError(t, db.Raw(`SELECT seq, kind, space_skey, rkey, rev, operation, cid
		FROM space_events ORDER BY seq, kind, space_skey, rkey`).Scan(&events).Error)
	require.Equal(t, []event{
		{
			Kind:      "commit",
			SpaceSkey: "kept",
			Rkey:      "b",
			Rev:       revB2,
			Operation: "update",
			Cid:       "cid-b2",
		},
		{
			Kind:      "commit",
			SpaceSkey: "kept",
			Rkey:      "c",
			Rev:       revC,
			Operation: "create",
			Cid:       "cid-c",
		},
		{Kind: "commit", SpaceSkey: "kept", Rkey: "d", Rev: revD2, Operation: "delete"},
		{Kind: "remote_commit", SpaceSkey: "kept", Rkey: "x", Rev: revX2, Operation: "delete"},
		{Kind: "space_deleted", SpaceSkey: "gone"},
		{
			Seq: 1, Kind: "commit", SpaceSkey: "kept", Rkey: "a", Rev: revA,
			Operation: "create", Cid: "cid-a",
		},
	}, events)

	type op struct {
		SpaceSkey string
		Rkey      string
		Rev       string
		Cid       string
		Prev      string
	}
	var ops []op
	require.NoError(t, db.Raw(`SELECT space_skey, rkey, rev, cid, prev
		FROM space_ops ORDER BY rkey, rev`).Scan(&ops).Error)
	require.Equal(t, []op{
		{SpaceSkey: "kept", Rkey: "a", Rev: revA, Cid: "cid-a"},
		{SpaceSkey: "kept", Rkey: "b", Rev: revB, Cid: "cid-b1"},
		{SpaceSkey: "kept", Rkey: "b", Rev: revB2, Cid: "cid-b2", Prev: "cid-b1"},
		{SpaceSkey: "kept", Rkey: "c", Rev: revC, Cid: "cid-c"},
		{SpaceSkey: "kept", Rkey: "d", Rev: revD, Cid: "cid-d"},
		{SpaceSkey: "kept", Rkey: "d", Rev: revD2, Prev: "cid-d"},
	}, ops)

	var rkeys []string
	require.NoError(t, db.Raw(
		`SELECT rkey FROM space_records ORDER BY rkey`).Scan(&rkeys).Error)
	require.Equal(t, []string{"a", "b", "c"}, rkeys, "deleted records' rows are gone")
	var remote int64
	require.NoError(t, db.Raw(`SELECT COUNT(*) FROM space_remote_records`).Scan(&remote).Error)
	require.Zero(t, remote)
	require.False(t, db.Migrator().HasColumn("space_records", "deleted_at"))
	require.False(t, db.Migrator().HasColumn("space_remote_records", "seq"))
	require.False(t, db.Migrator().HasColumn("deleted_spaces", "seq"))
}
