package spaces_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	notify_testutil "github.com/habitat-network/habitat/internal/notify/testutil"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// remoteSpace is a space whose authority is another host: this store holds no
// row for it.
var remoteSpace = habitat_syntax.ConstructSpaceURI(
	"did:plc:elsewhere", "org.atgrp.inbox", "self",
)

func TestStoreApplyWritesHoldsRemoteRepoWithoutSpace(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	coll := syntax.NSID("network.habitat.note")

	results, err := s.ApplyWrites(t.Context(), remoteSpace, alice, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: coll,
		Rkey:       "k1",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.NoError(t, err)

	exists, err := s.CheckSpaceExists(t.Context(), remoteSpace)
	require.NoError(t, err)
	require.False(t, exists, "the authority is elsewhere, so no space row is created")

	rec, err := s.GetRecord(t.Context(), remoteSpace, alice, coll, "k1")
	require.NoError(t, err)
	require.EqualValues(t, 1, rec.Value["x"])

	var want spacecommit.LtHash
	want.Add(spacecommit.RecordElement(coll, "k1", results[0].Cid.String()))
	commit, err := s.RepoHeadCommit(t.Context(), remoteSpace, alice)
	require.NoError(t, err)
	require.Equal(t, want.Sum(), commit.Data)

	spacesHeld, err := s.ListSpaces(t.Context(), alice, nil, nil)
	require.NoError(t, err)
	require.Equal(t, []habitat_syntax.SpaceURI{remoteSpace}, spacesHeld)
}

func TestStoreApplyWritesNotifiesOnlyHostedSpaces(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(notifier.Listen))
	write := []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "network.habitat.note",
		Rkey:       "k1",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}}

	_, err := s.ApplyWrites(t.Context(), remoteSpace, alice, write)
	require.NoError(t, err)
	require.Empty(t, notifier.Writes, "a space hosted elsewhere has no syncers registered here")

	hosted, err := s.CreateSpace(
		t.Context(), orgID, groupType, "test", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	_, err = s.ApplyWrites(t.Context(), hosted, alice, write)
	require.NoError(t, err)
	require.Len(t, notifier.Writes, 1, "the same call notifies a hosted space's syncers")
}

func TestStoreApplyWritesRefusesMissingLocalSpace(t *testing.T) {
	s := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithLocalIdentities(spaces_testutil.LocalDIDs{"did:plc:elsewhere"}))

	_, err := s.ApplyWrites(t.Context(), remoteSpace, alice, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "network.habitat.note",
		Rkey:       "k1",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound, "a local authority's space is never remote")
}

// A write that arrives before its space exists here is held as a remote
// writer, with no space revision. Creating the space here later sequences
// that writer, so listWriters never reports an empty spaceRev.
func TestStoreCreateSpaceSequencesWritersHeldBeforeIt(t *testing.T) {
	ctx := t.Context()
	s := spaces_testutil.NewTestStore(t)
	inbox := habitat_syntax.ConstructSpaceURI(orgID, "org.atgrp.inbox", "self")
	_, err := s.ApplyWrites(ctx, inbox, alice, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "org.atgrp.invite",
		Rkey:       "k1",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.NoError(t, err)

	_, err = s.CreateSpace(ctx, orgID, "org.atgrp.inbox", "self",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)

	spaceRev, repos, err := s.ListWritersSince(ctx, inbox, "")
	require.NoError(t, err)
	require.Len(t, repos, 1)
	require.Equal(t, alice, repos[0].DID)
	require.NotEmpty(t, repos[0].SpaceRev)
	require.Equal(t, spaceRev, repos[0].SpaceRev)
}
