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

func TestStoreApplyRemoteWritesHoldsRepoWithoutSpace(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	coll := syntax.NSID("network.habitat.note")

	results, err := s.ApplyRemoteWrites(t.Context(), remoteSpace, alice, []spaces.Write{{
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

func TestStoreApplyRemoteWritesRefusesHostedSpace(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri, err := s.CreateSpace(
		t.Context(), orgID, groupType, "test", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	_, err = s.ApplyRemoteWrites(t.Context(), uri, alice, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "network.habitat.note",
		Rkey:       "k1",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.ErrorIs(t, err, spaces.ErrSpaceHostedHere)
}

func TestStoreApplyRemoteWritesSkipsLocalSyncers(t *testing.T) {
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithNotifier(notifier))

	_, err := s.ApplyRemoteWrites(t.Context(), remoteSpace, alice, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "network.habitat.note",
		Rkey:       "k1",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.NoError(t, err)
	require.Empty(t, notifier.Writes, "a space hosted elsewhere has no syncers registered here")
}

func TestStoreApplyRemoteWritesRefusesMissingLocalSpace(t *testing.T) {
	s := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithLocalIdentities(spaces_testutil.LocalDIDs{"did:plc:elsewhere"}))

	_, err := s.ApplyRemoteWrites(t.Context(), remoteSpace, alice, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "network.habitat.note",
		Rkey:       "k1",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound, "a local authority's space is never remote")
}
