package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestServer_RemoteSpaceRepoServedToItsAuthority covers a repo kept here in a
// space whose authority is another host: the authority reads it back the way
// any syncer reads a repo, with a space credential and a MAC from the repo's
// own key.
func TestServer_RemoteSpaceRepoServedToItsAuthority(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	// A server that authorizes every request with a space credential, the way
	// the authority reads.
	inbox := habitat_syntax.ConstructSpaceURI("did:plc:authority", "org.atgrp.inbox", "self")
	credTS := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithDB(ts.DB),
		handlers_testutil.WithFGA(ts.FGA),
		handlers_testutil.WithHive(ts.Hive),
		handlers_testutil.WithHostKey(ts.HostKey),
		handlers_testutil.WithSpaceStore(ts.SpaceStore),
		handlers_testutil.WithVerifier(
			authn.ValidatorMethodSpaceCredential,
			&authntest.Verifier{Caller: authn.SpaceCredential{Space: inbox}},
		),
	)

	group, err := ts.Hive.MintIdentity(t.Context(), "remotegroup", "example.com")
	require.NoError(t, err)
	groupKEM, err := ts.Hive.KEMKeyForDID(t.Context(), group.DID)
	require.NoError(t, err)

	coll := syntax.NSID("org.atgrp.invite")
	results, err := ts.SpaceStore.ApplyWrites(t.Context(), inbox, group.DID, []spaces.Write{{
		Action:     spaces.WriteCreate,
		Collection: coll,
		Rkey:       "k1",
		Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	}})
	require.NoError(t, err)

	params := func() url.Values {
		return url.Values{"space": {inbox.String()}, "repo": {group.DID.String()}}
	}

	t.Run("getLatestCommit", func(t *testing.T) {
		header, keyShare, secret := encapsulate(t, groupKEM, spacecommit.CommitMACType)
		w := macCall(t, credTS.Handler(spacehandler.GetLatestCommit), params(), header)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out comatproto.ComAtprotoSpaceGetLatestCommitOutput
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.NoError(t, spacecommit.FromXRPC(out.Commit).
			Verify(inbox, group.DID, w.Header(), keyShare, secret))
	})

	t.Run("listRepoOps", func(t *testing.T) {
		header, _, _ := encapsulate(t, groupKEM, spacecommit.CommitMACType)
		w := macCall(t, credTS.Handler(spacehandler.ListRepoOps), params(), header)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out comatproto.ComAtprotoSpaceListRepoOpsOutput
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Len(t, out.Ops, 1)
		require.NotNil(t, out.Ops[0].Cid)
		require.Equal(t, results[0].Cid.String(), *out.Ops[0].Cid)
	})

	t.Run("getRecord", func(t *testing.T) {
		header, _, _ := encapsulate(t, groupKEM, spacecommit.RecordMACType)
		p := params()
		p.Set("collection", coll.String())
		p.Set("rkey", "k1")
		w := macCall(t, credTS.Handler(spacehandler.GetRecord), p, header)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	})

	t.Run("getRepo", func(t *testing.T) {
		header, _, _ := encapsulate(t, groupKEM, spacecommit.CommitMACType)
		w := macCall(t, credTS.Handler(spacehandler.GetRepo), params(), header)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	})
}
