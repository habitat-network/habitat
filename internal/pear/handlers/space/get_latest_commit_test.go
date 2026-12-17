package space_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

func TestServer_GetLatestCommit(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	store := ts.SpaceStore

	// TestServer_GetLatestCommit returns the commit over the repo's head: its
	// repo, space and the repo's LtHash digest.
	t.Run("returns the commit at head", func(t *testing.T) {
		uri, err := store.CreateSpace(
			t.Context(),
			org,
			groupTp,
			"test",
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))
		_, _, err = store.PutRecord(
			t.Context(),
			uri,
			owner,
			groupTp,
			"k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
		)
		require.NoError(t, err)

		var out comatproto.ComAtprotoSpaceGetLatestCommitOutput
		code := httpx_testutil.NewTestXRPCClient(t).Query(
			ts.Handler(spacehandler.GetLatestCommit),
			url.Values{"space": {uri.String()}, "repo": {owner.String()}}, &out,
		)
		require.Equal(t, http.StatusOK, code)

		require.Equal(t, int64(spacecommit.Version), out.Commit.Ver)
		require.Equal(t, owner.String(), out.Commit.Repo)
		require.Equal(t, uri.AtSpace().String(), out.Commit.Space)

		rev, wantHash, found, err := store.RepoHead(t.Context(), uri, owner)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, wantHash, []byte(out.Commit.Data))
		require.Equal(t, rev, out.Commit.Rev)
	})

	// A repo whose records have all been deleted is cleared, not removed: it
	// answers with the empty repo's commit at its new rev.
	t.Run("returns the empty commit for a cleared repo", func(t *testing.T) {
		uri, err := store.CreateSpace(
			t.Context(),
			org,
			groupTp,
			"cleared",
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))
		_, _, err = store.PutRecord(
			t.Context(),
			uri,
			owner,
			groupTp,
			"k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
		)
		require.NoError(t, err)
		written, _, _, err := store.RepoHead(t.Context(), uri, owner)
		require.NoError(t, err)
		require.NoError(t, store.DeleteRecord(t.Context(), uri, owner, groupTp, "k1"))

		var out comatproto.ComAtprotoSpaceGetLatestCommitOutput
		code := httpx_testutil.NewTestXRPCClient(t).Query(
			ts.Handler(spacehandler.GetLatestCommit),
			url.Values{"space": {uri.String()}, "repo": {owner.String()}}, &out,
		)
		require.Equal(t, http.StatusOK, code)
		require.Greater(t, out.Commit.Rev, written)
		var empty spacecommit.LtHash
		require.Equal(t, empty.Sum(), []byte(out.Commit.Data))
	})

	// TestServer_GetLatestCommit_EmptyRepo returns repo-not-found when the repo
	// was never written in the space.
	t.Run("returns not found for an empty repo", func(t *testing.T) {
		uri, err := store.CreateSpace(
			t.Context(),
			org,
			groupTp,
			"empty",
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))

		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Query(
			ts.Handler(spacehandler.GetLatestCommit),
			url.Values{"space": {uri.String()}, "repo": {owner.String()}}, &out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}
