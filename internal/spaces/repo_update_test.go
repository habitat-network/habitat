package spaces_test

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

func remoteWrite(t *testing.T, s *spaces.Store, rkey syntax.RecordKey, x int) {
	t.Helper()
	_, err := s.ApplyRemoteWrites(t.Context(), remoteSpace, alice, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: "network.habitat.note",
		Rkey:       rkey,
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": x}),
	}})
	require.NoError(t, err)
}

func TestStoreRemoteWriteQueuesRepoUpdate(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	remoteWrite(t, s, "k1", 1)
	now := time.Now()

	commit, err := s.RepoHeadCommit(t.Context(), remoteSpace, alice)
	require.NoError(t, err)

	due, err := s.ClaimRepoUpdates(t.Context(), now, 10)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, remoteSpace, due[0].Space)
	require.Equal(t, alice, due[0].Repo)
	require.Equal(t, syntax.TID(commit.Rev), due[0].Rev)
	require.Equal(t, commit.Data, due[0].Data)

	again, err := s.ClaimRepoUpdates(t.Context(), now, 10)
	require.NoError(t, err)
	require.Empty(t, again, "a leased update isn't handed out twice")
}

func TestStoreRepoUpdateCoalescesToNewestRev(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	remoteWrite(t, s, "k1", 1)
	remoteWrite(t, s, "k2", 2)
	now := time.Now()

	commit, err := s.RepoHeadCommit(t.Context(), remoteSpace, alice)
	require.NoError(t, err)
	due, err := s.ClaimRepoUpdates(t.Context(), now, 10)
	require.NoError(t, err)
	require.Len(t, due, 1, "one pending update per repo")
	require.Equal(t, syntax.TID(commit.Rev), due[0].Rev)
	require.Equal(t, commit.Data, due[0].Data)
}

func TestStoreHostedWriteQueuesNoRepoUpdate(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri, err := s.CreateSpace(
		t.Context(), orgID, groupType, "test", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	_, _, err = s.PutRecord(t.Context(), uri, alice, "network.habitat.note", "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
	require.NoError(t, err)

	due, err := s.ClaimRepoUpdates(t.Context(), time.Now(), 10)
	require.NoError(t, err)
	require.Empty(t, due, "the space's own host needs no notification")
}

func TestStoreCompleteRepoUpdateDeliveredRemovesIt(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	remoteWrite(t, s, "k1", 1)
	now := time.Now()
	due, err := s.ClaimRepoUpdates(t.Context(), now, 10)
	require.NoError(t, err)
	require.Len(t, due, 1)

	done, err := s.CompleteRepoUpdate(t.Context(), due[0], now, spaces.UpdateDelivered)
	require.NoError(t, err)
	require.True(t, done)

	later, err := s.ClaimRepoUpdates(t.Context(), now.Add(48*time.Hour), 10)
	require.NoError(t, err)
	require.Empty(t, later)
}

func TestStoreCompleteRepoUpdateRetryBacksOff(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	remoteWrite(t, s, "k1", 1)
	now := time.Now()
	due, err := s.ClaimRepoUpdates(t.Context(), now, 10)
	require.NoError(t, err)

	done, err := s.CompleteRepoUpdate(t.Context(), due[0], now, spaces.UpdateRetry)
	require.NoError(t, err)
	require.True(t, done)

	soon, err := s.ClaimRepoUpdates(t.Context(), now.Add(time.Second), 10)
	require.NoError(t, err)
	require.Empty(t, soon, "a retry waits out its backoff")
	later, err := s.ClaimRepoUpdates(t.Context(), now.Add(time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, later, 1)
}

func TestStoreCompleteRepoUpdateKeepsNewerWrite(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	remoteWrite(t, s, "k1", 1)
	due, err := s.ClaimRepoUpdates(t.Context(), time.Now(), 10)
	require.NoError(t, err)
	remoteWrite(t, s, "k2", 2)

	done, err := s.CompleteRepoUpdate(t.Context(), due[0], time.Now(), spaces.UpdateDelivered)
	require.NoError(t, err)
	require.False(t, done, "the lease was superseded by a newer revision")

	commit, err := s.RepoHeadCommit(t.Context(), remoteSpace, alice)
	require.NoError(t, err)
	newer, err := s.ClaimRepoUpdates(t.Context(), time.Now(), 10)
	require.NoError(t, err)
	require.Len(t, newer, 1)
	require.Equal(t, syntax.TID(commit.Rev), newer[0].Rev)
}

func TestStoreRepoUpdateGivesUpAfterRepeatedFailures(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	remoteWrite(t, s, "k1", 1)

	now := time.Now()
	for range 20 {
		due, err := s.ClaimRepoUpdates(t.Context(), now, 10)
		require.NoError(t, err)
		if len(due) == 0 {
			now = now.Add(time.Hour)
			continue
		}
		_, err = s.CompleteRepoUpdate(t.Context(), due[0], now, spaces.UpdateRetry)
		require.NoError(t, err)
	}
	final, err := s.ClaimRepoUpdates(t.Context(), now.Add(time.Hour), 10)
	require.NoError(t, err)
	require.Empty(t, final, "an update that never lands is dropped")
}
