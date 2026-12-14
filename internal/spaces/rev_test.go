package spaces_test

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// TestRevsMovePastAHeadAheadOfTheClock covers a head minted by another
// instance whose clock runs ahead of this one's: the next write must still
// sort after it, or ListRepoOps(since) and the space's syncers miss it.
func TestRevsMovePastAHeadAheadOfTheClock(t *testing.T) {
	d := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	ctx := t.Context()
	space, err := s.CreateSpace(
		ctx, orgID, groupType, "skew", spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	putNote(t, s, space, alice, noteCollection, "a", "one")

	ahead := syntax.NewTIDFromTime(time.Now().Add(time.Hour), 0)
	require.NoError(t, d.Exec("UPDATE space_repo_heads SET rev = ?", ahead).Error)
	require.NoError(t, d.Exec("UPDATE spaces SET rev = ?", ahead).Error)

	_, err = s.ApplyWrites(ctx, space, alice, []spaces.Write{
		{
			Action: spaces.WritePut, Collection: noteCollection, Rkey: "a",
			Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "two"}),
		},
		{
			Action: spaces.WritePut, Collection: noteCollection, Rkey: "b",
			Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "three"}),
		},
	})
	require.NoError(t, err)

	rev, _, found, err := s.RepoHead(ctx, space, alice)
	require.NoError(t, err)
	require.True(t, found)
	require.Greater(t, rev, ahead.String(), "repo rev must pass the stored head")

	ops, _, err := listRepoOps(ctx, s, space, alice, spaces.OpsAfter(ahead), 10)
	require.NoError(t, err)
	require.Len(t, ops, 2, "both writes sort after the old head")
	require.Equal(t, rev, ops[0].Rev.String(), "the batch is one rev, the head")
	require.Equal(t, ops[0].Rev, ops[1].Rev)

	spaceRev, err := s.SpaceRev(ctx, space)
	require.NoError(t, err)
	require.Greater(t, spaceRev, ahead, "space rev must pass the stored one")
}

// TestRevsMovePastRecordsWithNoHead covers a repo that holds records here but
// no head (its PDS reported it as a remote writer): the head to pass is then
// the rev of the repo's last op.
func TestRevsMovePastRecordsWithNoHead(t *testing.T) {
	d := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	ctx := t.Context()
	space, err := s.CreateSpace(
		ctx, orgID, groupType, "skew", spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	putNote(t, s, space, alice, noteCollection, "a", "one")

	ahead := syntax.NewTIDFromTime(time.Now().Add(time.Hour), 0)
	require.NoError(t, d.Exec("UPDATE space_ops SET rev = ?", ahead).Error)
	require.NoError(t, d.Exec("DELETE FROM space_repo_heads").Error)

	putNote(t, s, space, alice, noteCollection, "b", "two")
	rev, _, found, err := s.RepoHead(ctx, space, alice)
	require.NoError(t, err)
	require.True(t, found)
	require.Greater(t, rev, ahead.String())
}
