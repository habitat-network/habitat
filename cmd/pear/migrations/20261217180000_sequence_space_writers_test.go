package migrations

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/stretchr/testify/require"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// A writer of a hosted space left with no space revision gets one, a remote
// space's writer keeps none, and a second run changes nothing.
func TestSequenceSpaceWriters(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))

	const owner, group = "did:web:bob.test", "did:web:group.example"
	inbox := habitat_syntax.ConstructSpaceURI(owner, "org.atgrp.inbox", "self")
	remote := habitat_syntax.ConstructSpaceURI("did:plc:elsewhere", "org.atgrp.inbox", "self")
	write := []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "org.atgrp.invite",
		Rkey:       "k1",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}}
	for _, space := range []habitat_syntax.SpaceURI{inbox, remote} {
		_, err := store.ApplyWrites(ctx, space, group, write)
		require.NoError(t, err)
	}
	_, err := store.CreateSpace(ctx, owner, "org.atgrp.inbox", "self",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	// As CreateSpace left it before it sequenced such writers.
	require.NoError(t, d.Exec(`UPDATE space_repos SET space_rev = ''`).Error)

	mc := PearMigrationContext{DB: d, Spaces: store}
	var first syntax.TID
	for i := range 2 {
		require.NoError(t, sequenceSpaceWriters(ctx, mc))
		spaceRev, repos, err := store.ListWritersSince(ctx, inbox, "")
		require.NoError(t, err)
		require.Len(t, repos, 1)
		require.NotEmpty(t, repos[0].SpaceRev)
		require.Equal(t, spaceRev, repos[0].SpaceRev)
		if i == 0 {
			first = repos[0].SpaceRev
		} else {
			require.Equal(t, first, repos[0].SpaceRev, "a second run changes nothing")
		}
	}
	var remoteRev string
	require.NoError(t, d.Raw(
		`SELECT space_rev FROM space_repos WHERE space_owner = ?`, "did:plc:elsewhere",
	).Scan(&remoteRev).Error)
	require.Empty(t, remoteRev)
}
