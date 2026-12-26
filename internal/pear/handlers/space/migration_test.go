package space_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const noteColl = syntax.NSID("network.habitat.note")

func putNote(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	rkey syntax.RecordKey,
) {
	t.Helper()
	_, _, err := ts.SpaceStore.PutRecord(
		t.Context(), uri, repo, noteColl, rkey,
		spaces_testutil.MustMarshalRecord(t, map[string]any{"k": rkey.String()}),
	)
	require.NoError(t, err)
}

func repoArchive(
	t *testing.T,
	ts *handlers_testutil.TestServer,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
) []byte {
	t.Helper()
	commit, blocks, err := ts.SpaceStore.RepoSnapshot(t.Context(), uri, repo)
	require.NoError(t, err)
	require.NotNil(t, commit)
	archive, err := spaces.SerializeRepoStar(uri, repo, *commit, blocks)
	require.NoError(t, err)
	return archive
}

func postStar(handler http.HandlerFunc, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/vnd.dasl.star")
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func TestServer_ClearRecords(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"clear",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	putNote(t, ts, uri, owner, "a")
	putNote(t, ts, uri, owner, "b")
	putNote(t, ts, uri, alice, "x")

	t.Run("rejects clearing another repo", func(t *testing.T) {
		var out struct{}
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(spacehandler.ClearRecords),
			comatproto.ComAtprotoSpaceClearRecordsInput{Space: uri.String(), Repo: alice.String()},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
		left, err := ts.SpaceStore.ListRecords(t.Context(), uri, alice, nil)
		require.NoError(t, err)
		require.Len(t, left, 1)
	})

	t.Run("deletes the caller's records", func(t *testing.T) {
		var out comatproto.ComAtprotoSpaceClearRecordsOutput
		code := httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(spacehandler.ClearRecords),
			comatproto.ComAtprotoSpaceClearRecordsInput{Space: uri.String(), Repo: owner.String()},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		left, err := ts.SpaceStore.ListRecords(t.Context(), uri, owner, nil)
		require.NoError(t, err)
		require.Empty(t, left)
		others, err := ts.SpaceStore.ListRecords(t.Context(), uri, alice, nil)
		require.NoError(t, err)
		require.Len(t, others, 1)
	})
}

func TestServer_ImportRepo(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"import",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	putNote(t, ts, uri, owner, "a")
	putNote(t, ts, uri, owner, "b")
	archive := repoArchive(t, ts, uri, owner)
	putNote(t, ts, uri, alice, "x")
	aliceArchive := repoArchive(t, ts, uri, alice)

	t.Run("needs the space to let the caller write", func(t *testing.T) {
		w := postStar(ts.Handler(spacehandler.ImportRepo), archive)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "SpaceNotFound")
	})
	require.NoError(t, ts.MemberManager.PutMember(
		t.Context(), uri, owner, memberspace.Member{Read: true, Write: true},
	))

	t.Run("restores the caller's repo from the archive", func(t *testing.T) {
		putNote(t, ts, uri, owner, "extra")
		w := postStar(ts.Handler(spacehandler.ImportRepo), archive)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		records, err := ts.SpaceStore.ListRecords(t.Context(), uri, owner, nil)
		require.NoError(t, err)
		var rkeys []string
		for _, r := range records {
			rkeys = append(rkeys, r.Rkey.String())
		}
		require.ElementsMatch(t, []string{"a", "b"}, rkeys)
	})

	t.Run("refuses another account's repo", func(t *testing.T) {
		w := postStar(ts.Handler(spacehandler.ImportRepo), aliceArchive)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "RepoMismatch")
	})

	t.Run("refuses an archive that fails verification", func(t *testing.T) {
		w := postStar(ts.Handler(spacehandler.ImportRepo), []byte("not a star archive"))
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "InvalidRepoFile")
	})

	t.Run("needs the space to exist", func(t *testing.T) {
		gone, err := ts.SpaceStore.CreateSpace(
			t.Context(),
			org,
			groupTp,
			"gone",
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		putNote(t, ts, gone, owner, "a")
		goneArchive := repoArchive(t, ts, gone, owner)
		require.NoError(t, ts.SpaceStore.DeleteSpace(t.Context(), gone))

		w := postStar(ts.Handler(spacehandler.ImportRepo), goneArchive)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "SpaceNotFound")
	})
}

func TestServer_SpaceMetaMigration(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	// The caller is the space's authority, as a migrating account is.
	uri, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		owner,
		groupTp,
		"meta",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	_, err = ts.Relations.SetUserRelation(t.Context(), uri, owner, habitat_syntax.AllAccess)
	require.NoError(t, err)
	policy := spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true}
	require.NoError(t, ts.SpaceStore.SetSpacePolicy(t.Context(), uri, policy))
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, alice))
	putNote(t, ts, uri, alice, "x")
	writers := func() map[syntax.DID]spaces.RepoInfo {
		repos, err := ts.SpaceStore.ListRepos(t.Context(), uri)
		require.NoError(t, err)
		byDID := map[syntax.DID]spaces.RepoInfo{}
		for _, r := range repos {
			byDID[r.DID] = r
		}
		return byDID
	}
	// The owner is a writer too: its relation records live in its repo.
	exported := writers()
	require.Contains(t, exported, alice)

	export := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(
			http.MethodGet, "/?space="+uri.String(), http.NoBody,
		)
		w := httptest.NewRecorder()
		spacehandler.ExportSpaceMeta(ts.Services, w, req)
		return w
	}

	w := export()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "application/vnd.dasl.star", w.Header().Get("Content-Type"))
	archive := w.Body.Bytes()

	// Lose the space, as on the old host going away, then restore it.
	require.NoError(t, ts.SpaceLifecycle.Delete(t.Context(), uri))
	w = postStar(ts.Handler(spacehandler.ImportSpaceMeta), archive)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	got, err := ts.SpaceStore.GetSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.Equal(t, policy, got)
	members, err := ts.MemberManager.ListMembers(t.Context(), uri)
	require.NoError(t, err)
	var dids []syntax.DID
	for _, entry := range members {
		dids = append(dids, entry.DID)
	}
	require.Contains(t, dids, alice)
	restored := writers()
	require.Equal(t, exported[alice].Rev, restored[alice].Rev)
	require.Equal(t, exported[alice].Hash, restored[alice].Hash)
	require.Equal(t, exported[alice].SpaceRev, restored[alice].SpaceRev)
	records, err := ts.SpaceStore.ListRecords(t.Context(), uri, alice, nil)
	require.NoError(t, err)
	require.Empty(t, records, "records arrive with the writer's own importRepo")

	t.Run("importing over an existing space replaces its members", func(t *testing.T) {
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, "did:plc:late"))
		w := postStar(ts.Handler(spacehandler.ImportSpaceMeta), archive)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		members, err := ts.MemberManager.ListMembers(t.Context(), uri)
		require.NoError(t, err)
		var dids []syntax.DID
		for _, entry := range members {
			dids = append(dids, entry.DID)
		}
		require.Contains(t, dids, alice)
	})

	t.Run("only the authority may create the space", func(t *testing.T) {
		// A space under another account's name, which the caller does not own.
		foreign, err := ts.SpaceLifecycle.Create(
			t.Context(),
			"did:plc:elsewhere",
			groupTp,
			"foreign",
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		// The caller may not export it either.
		req := httptest.NewRequest(http.MethodGet, "/?space="+foreign.String(), http.NoBody)
		refused := httptest.NewRecorder()
		spacehandler.ExportSpaceMeta(ts.Services, refused, req)
		require.Equal(t, http.StatusBadRequest, refused.Code, refused.Body.String())
		require.Contains(t, refused.Body.String(), "SpaceNotFound")

		foreignArchive, err := spaces.WriteSpaceMetaStar(spaces.SpaceMeta{
			Space: foreign, Policy: spaces.Policy{Type: spaces.PolicyMemberSpace},
		})
		require.NoError(t, err)
		require.NoError(t, ts.SpaceLifecycle.Delete(t.Context(), foreign))

		w := postStar(ts.Handler(spacehandler.ImportSpaceMeta), foreignArchive)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Contains(t, w.Body.String(), "NotAuthorized")
		ok, err := ts.SpaceStore.CheckSpaceExists(t.Context(), foreign)
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("refuses an archive that fails verification", func(t *testing.T) {
		w := postStar(ts.Handler(spacehandler.ImportSpaceMeta), []byte("not a star archive"))
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "InvalidSpaceMeta")
	})
}

// TestServer_ImportSpaceMetaHidesWhetherASpaceExists checks that a caller a
// space does not admit gets one answer from importSpaceMeta, whether the space
// is missing, exists or was deleted.
func TestServer_ImportSpaceMetaHidesWhetherASpaceExists(t *testing.T) {
	session := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(
		t, handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
	)
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
		t.Context(),
		atgrp.CreateGroupInput{
			Handle:  "gardeners",
			Creator: owner,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
		},
	)
	require.NoError(t, err)

	const authority = syntax.DID("did:plc:elsewhere")
	policy := spaces.Policy{Type: spaces.PolicyMemberSpace}
	missing := habitat_syntax.ConstructSpaceURI(authority, groupTp, "missing")
	existing, err := ts.SpaceLifecycle.Create(t.Context(), authority, groupTp, "existing", policy)
	require.NoError(t, err)
	deleted, err := ts.SpaceLifecycle.Create(t.Context(), authority, groupTp, "deleted", policy)
	require.NoError(t, err)
	require.NoError(t, ts.SpaceLifecycle.Delete(t.Context(), deleted))

	importMeta := func(t *testing.T, space habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
		t.Helper()
		archive, err := spaces.WriteSpaceMetaStar(spaces.SpaceMeta{Space: space, Policy: policy})
		require.NoError(t, err)
		req := httptest.NewRequest(
			http.MethodPost, "/xrpc/com.atproto.space.importSpaceMeta", bytes.NewReader(archive),
		)
		req.Header.Set("Content-Type", "application/vnd.dasl.star")
		w := httptest.NewRecorder()
		ts.Server.ServeHTTP(w, req)
		return w
	}

	manage := []string{"space:*?authority=*&collection=*&manage=create&manage=update&manage=delete"}
	callers := []struct {
		name   string
		caller authn.Caller
	}{
		{"account", authn.Account{DID: alice}},
		{"group session", authn.GroupSession{
			Group: group, Authorizer: owner, Scopes: scope.Granted(manage, group),
		}},
		{"group session whose token does not manage", authn.GroupSession{
			Group: group, Authorizer: owner,
			Scopes: scope.Granted([]string{"space:*?authority=*&collection=*"}, group),
		}},
	}
	for _, tt := range callers {
		t.Run(tt.name, func(t *testing.T) {
			session.Caller = tt.caller
			want := importMeta(t, missing)
			require.Equal(t, http.StatusForbidden, want.Code, want.Body.String())
			require.JSONEq(
				t,
				`{"error":"NotAuthorized","message":"the caller may not import this space"}`,
				want.Body.String(),
			)
			for _, space := range []habitat_syntax.SpaceURI{existing, deleted} {
				got := importMeta(t, space)
				require.Equal(t, want.Code, got.Code, space)
				require.Equal(t, want.Header(), got.Header(), space)
				require.Equal(t, want.Body.String(), got.Body.String(), space)
			}
		})
	}
}
