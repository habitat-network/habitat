package spaces_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

func remoteWrite(t *testing.T, s *spaces.Store, rkey syntax.RecordKey, x int) error {
	t.Helper()
	_, err := s.ApplyWrites(t.Context(), remoteSpace, alice, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "network.habitat.note",
		Rkey:       rkey,
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": x}),
	}})
	return err
}

func TestStoreRemoteWriteQueuesRepoUpdate(t *testing.T) {
	log := &spaces_testutil.RepoUpdateLog{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(log.Listen))
	require.NoError(t, remoteWrite(t, s, "k1", 1))
	first, err := s.RepoHeadCommit(t.Context(), remoteSpace, alice)
	require.NoError(t, err)
	require.NoError(t, remoteWrite(t, s, "k2", 2))
	second, err := s.RepoHeadCommit(t.Context(), remoteSpace, alice)
	require.NoError(t, err)

	require.Equal(t, []spaces_testutil.RepoUpdate{
		{Space: remoteSpace, Repo: alice, Rev: syntax.TID(first.Rev)},
		{Space: remoteSpace, Repo: alice, Rev: syntax.TID(second.Rev)},
	}, log.Updates(), "one update per write, at the repo's new head")
}

func TestStoreHostedWriteQueuesNoRepoUpdate(t *testing.T) {
	log := &spaces_testutil.RepoUpdateLog{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(log.Listen))
	uri, err := s.CreateSpace(
		t.Context(), orgID, groupType, "test", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(t.Context(), uri, alice, "network.habitat.note", "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
	require.NoError(t, err)

	require.Empty(t, log.Updates(), "the space's own host needs no notification")
}

var errQueueDown = errors.New("queue down")

// failingQueue fails every write's event inside the write's transaction, as
// happens when the event can't be dispatched.
func failingQueue(events *spaceevents.Dispatcher) {
	events.RecordsWritten.Sync(
		func(context.Context, *gorm.DB, spaceevents.RecordsWritten) error {
			return errQueueDown
		})
}

func TestStoreRemoteWriteFailsWithoutItsRepoUpdate(t *testing.T) {
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(failingQueue))
	require.ErrorIs(t, remoteWrite(t, s, "k1", 1), errQueueDown)

	_, err := s.GetRecord(t.Context(), remoteSpace, alice, "network.habitat.note", "k1")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound, "the write rolled back with its update")
}
