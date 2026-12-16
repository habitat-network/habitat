package handlers_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestServer_NotifyWrite(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	store := ts.SpaceStore
	rev := syntax.NewTIDNow(0).String()

	// The default test server authenticates service auth as did:plc:owner.
	// privateSpace is a space of org's that owner is not in; newSpace makes
	// owner a member, so a writer.
	privateSpace := func(t *testing.T, name string) habitat_syntax.SpaceURI {
		t.Helper()
		uri, err := store.CreateSpace(
			t.Context(),
			org,
			groupTp,
			habitat_syntax.SpaceKey(name),
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		return uri
	}
	newSpace := func(t *testing.T, name string) habitat_syntax.SpaceURI {
		t.Helper()
		uri := privateSpace(t, name)
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))
		return uri
	}
	// notified are the repos reported for uri. The space's authority has a
	// repo of its own there, the member list it publishes, which is left out.
	notified := func(t *testing.T, uri habitat_syntax.SpaceURI) []spaces.RepoInfo {
		t.Helper()
		repos, err := store.ListRepos(t.Context(), uri)
		require.NoError(t, err)
		return slices.DeleteFunc(repos, func(r spaces.RepoInfo) bool { return r.DID == org })
	}
	notify := func(
		t *testing.T, ts *handlers_testutil.TestServer, uri habitat_syntax.SpaceURI, repo syntax.DID,
	) (int, string) {
		t.Helper()
		body, err := json.Marshal(comatproto.ComAtprotoSpaceNotifyRepoUpdateInput{
			Space: uri.String(), Repo: repo.String(),
			RepoRev: rev, Data: atdata.Bytes("digest"),
		})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		spacehandler.NotifyWrite(ts.Services, w, httptest.NewRequest(
			http.MethodPost, "/xrpc/com.atproto.space.notifyRepoUpdate", bytes.NewReader(body),
		))
		var out atclient.ErrorBody
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out.Name
	}

	t.Run("registers a repo written directly at its own PDS", func(t *testing.T) {
		uri := newSpace(t, "remote-write")

		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(spacehandler.NotifyWrite),
			comatproto.ComAtprotoSpaceNotifyRepoUpdateInput{
				Space: uri.String(), Repo: "did:plc:owner",
				RepoRev: rev, Data: atdata.Bytes("some-digest-bytes-xx"),
			},
			&out,
		)
		require.Equal(t, http.StatusOK, code)

		repos := notified(t, uri)
		require.Len(t, repos, 1)
		require.Equal(t, rev, repos[0].Rev)
		require.Equal(t, []byte("some-digest-bytes-xx"), repos[0].Hash)
	})

	t.Run("rejects notifying for another repo", func(t *testing.T) {
		uri := newSpace(t, "foreign-repo")

		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(spacehandler.NotifyWrite),
			comatproto.ComAtprotoSpaceNotifyRepoUpdateInput{
				Space: uri.String(), Repo: "did:plc:alice",
				RepoRev: rev, Data: atdata.Bytes("digest"),
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)

		code, name := notify(t, ts, uri, alice)
		require.Equal(t, http.StatusBadRequest, code)
		require.Equal(t, "InvalidRequest", name)
		require.Empty(t, notified(t, uri))
	})

	t.Run("an account the space does not let write is told there is no space", func(t *testing.T) {
		uri := privateSpace(t, "not-a-writer")
		code, name := notify(t, ts, uri, owner)
		require.Equal(t, http.StatusBadRequest, code)
		require.Equal(t, "SpaceNotFound", name)

		// A reader is no better placed.
		require.NoError(t, ts.MemberManager.PutMember(
			t.Context(), uri, owner, memberspace.Member{Read: true},
		))
		code, name = notify(t, ts, uri, owner)
		require.Equal(t, http.StatusBadRequest, code)
		require.Equal(t, "SpaceNotFound", name)

		require.Empty(t, notified(t, uri))
	})

	t.Run("only service auth is taken", func(t *testing.T) {
		uri := newSpace(t, "oauth-only")
		oauth := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(ts.DB),
			handlers_testutil.WithSpaceStore(ts.SpaceStore),
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: owner}},
			),
		)
		code, name := notify(t, oauth, uri, owner)
		require.Equal(t, http.StatusUnauthorized, code)
		require.Equal(t, "Unauthorized", name)
	})

	t.Run("rejects a rev that isn't a TID or is in the future", func(t *testing.T) {
		uri := newSpace(t, "bad-rev")
		future := syntax.NewTID(time.Now().Add(time.Hour).UnixMicro(), 0).String()

		for _, bad := range []string{"3lrev", future} {
			var out struct{}
			code := httpx_testutil.NewTestXRPCClient(t).Procedure(
				ts.Handler(spacehandler.NotifyWrite),
				comatproto.ComAtprotoSpaceNotifyRepoUpdateInput{
					Space: uri.String(), Repo: "did:plc:owner",
					RepoRev: bad, Data: atdata.Bytes("digest"),
				},
				&out,
			)
			require.Equal(t, http.StatusBadRequest, code, bad)
		}
		require.Empty(t, notified(t, uri))
	})

	t.Run("space not found", func(t *testing.T) {
		missing := habitat_syntax.ConstructSpaceURI(org, groupTp, "nonexistent")

		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(spacehandler.NotifyWrite),
			comatproto.ComAtprotoSpaceNotifyRepoUpdateInput{
				Space: missing.String(), Repo: "did:plc:owner",
				RepoRev: rev, Data: atdata.Bytes("digest"),
			},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})
}
