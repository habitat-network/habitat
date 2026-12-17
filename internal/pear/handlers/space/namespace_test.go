package space_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// typed is the part of a nested lexicon object these tests inspect.
type typed struct {
	Type string `json:"$type"`
}

// TestServer_SpaceEndpointsEncodeComAtprotoTypes pins that the space handlers
// encode com.atproto.* output types, so $type values in the response match the
// lexicons the methods are served under.
func TestServer_SpaceEndpointsEncodeComAtprotoTypes(t *testing.T) {
	cred := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithVerifier(
			authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: owner}},
		),
		handlers_testutil.WithVerifier(authn.ValidatorMethodSpaceCredential, cred),
	)
	spaceURI, err := ts.SpaceStore.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"ns",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	cred.Caller = authn.SpaceCredential{Space: spaceURI}
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), spaceURI, owner))
	_, _, err = ts.SpaceStore.PutRecord(
		t.Context(), spaceURI, owner, "network.habitat.note", "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	simpleURI, err := ts.SpaceLifecycle.Create(
		t.Context(),
		owner,
		groupTp,
		habitat_syntax.SpaceKey("simple"),
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	query := func(t *testing.T, handler http.HandlerFunc, nsid string, params url.Values) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/xrpc/"+nsid+"?"+params.Encode(), http.NoBody)
		w := httptest.NewRecorder()
		handler(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w.Body.Bytes()
	}

	spaceParams := url.Values{"space": {spaceURI.String()}, "repo": {owner.String()}}

	t.Run("listSpaces", func(t *testing.T) {
		var out struct {
			Spaces []typed `json:"spaces"`
		}
		body := query(
			t,
			ts.Handler(spacehandler.ListSpaces),
			"com.atproto.space.listSpaces",
			url.Values{},
		)
		require.NoError(t, json.Unmarshal(body, &out))
		require.NotEmpty(t, out.Spaces)
		require.Equal(t, "com.atproto.space.listSpaces#spaceView", out.Spaces[0].Type)
	})

	t.Run("listWriters", func(t *testing.T) {
		var out struct {
			Repos []typed `json:"repos"`
		}
		body := query(
			t,
			ts.Handler(spacehandler.ListWriters),
			"com.atproto.space.listWriters",
			url.Values{"space": {spaceURI.String()}},
		)
		require.NoError(t, json.Unmarshal(body, &out))
		require.NotEmpty(t, out.Repos)
		require.Equal(t, "com.atproto.space.defs#repoWrite", out.Repos[0].Type)
	})

	t.Run("listRecords", func(t *testing.T) {
		var out struct {
			Records []typed `json:"records"`
		}
		body := query(
			t,
			ts.Handler(spacehandler.ListRecords),
			"com.atproto.space.listRecords",
			spaceParams,
		)
		require.NoError(t, json.Unmarshal(body, &out))
		require.NotEmpty(t, out.Records)
		require.Equal(t, "com.atproto.space.listRecords#record", out.Records[0].Type)
	})

	t.Run("listRepoOps", func(t *testing.T) {
		var out struct {
			Ops    []typed `json:"ops"`
			Commit typed   `json:"commit"`
		}
		body := query(
			t,
			ts.Handler(spacehandler.ListRepoOps),
			"com.atproto.space.listRepoOps",
			spaceParams,
		)
		require.NoError(t, json.Unmarshal(body, &out))
		require.NotEmpty(t, out.Ops)
		require.Equal(t, "com.atproto.space.listRepoOps#opEntry", out.Ops[0].Type)
		require.Equal(t, "com.atproto.space.defs#commit", out.Commit.Type)
	})

	t.Run("getLatestCommit", func(t *testing.T) {
		var out struct {
			Commit typed `json:"commit"`
		}
		body := query(
			t,
			ts.Handler(spacehandler.GetLatestCommit),
			"com.atproto.space.getLatestCommit",
			spaceParams,
		)
		require.NoError(t, json.Unmarshal(body, &out))
		require.Equal(t, "com.atproto.space.defs#commit", out.Commit.Type)
	})

	t.Run("applyWrites", func(t *testing.T) {
		input, err := json.Marshal(map[string]any{
			"space": spaceURI.String(),
			"repo":  owner.String(),
			"writes": []any{map[string]any{
				"$type":      "com.atproto.space.applyWrites#create",
				"collection": "network.habitat.note",
				"rkey":       "ns-com",
				"value":      map[string]any{"x": 2},
			}},
		})
		require.NoError(t, err)
		req := httptest.NewRequest(
			http.MethodPost, "/xrpc/com.atproto.space.applyWrites", bytes.NewReader(input),
		)
		w := httptest.NewRecorder()
		spacehandler.ApplyWrites(ts.Services, w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var out struct {
			Results []typed `json:"results"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Len(t, out.Results, 1)
		require.Equal(t, "com.atproto.space.applyWrites#createResult", out.Results[0].Type)
	})

	t.Run("memberspace listMembers", func(t *testing.T) {
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), simpleURI, "did:plc:member"))
		params := url.Values{"space": {simpleURI.String()}}
		var out struct {
			Members []typed `json:"members"`
		}
		body := query(
			t,
			ts.Handler(spacehandler.ListMembers),
			"com.atproto.memberspace.listMembers",
			params,
		)
		require.NoError(t, json.Unmarshal(body, &out))
		require.NotEmpty(t, out.Members)
		require.Equal(t, "com.atproto.memberspace.defs#member", out.Members[0].Type)
	})
}
