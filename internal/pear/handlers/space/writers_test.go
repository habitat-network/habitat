package space_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// writerView is the part of a listWriters entry these tests inspect.
type writerView struct {
	Type string `json:"$type"`
	Repo string `json:"repo"`
}

func TestServer_RemoveWriterShowsInListWriters(t *testing.T) {
	cred := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithVerifier(
			// The space's authority, which alone removes its writers.
			authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: org}},
		),
		handlers_testutil.WithVerifier(authn.ValidatorMethodSpaceCredential, cred),
	)
	store := ts.SpaceStore
	uri, err := store.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"writers",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	cred.Caller = authn.SpaceCredential{Space: uri}
	writes := 0
	put := func() {
		t.Helper()
		// Each write differs from the last: an unchanged record is a no-op.
		writes++
		_, _, err := store.PutRecord(t.Context(), uri, owner, "network.habitat.note", "k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": writes}))
		require.NoError(t, err)
	}
	put()

	list := func(params url.Values) (repos []writerView, cursor string) {
		t.Helper()
		var out struct {
			Repos  []writerView `json:"repos"`
			Cursor string       `json:"cursor"`
		}
		params.Set("space", uri.String())
		code := httpx_testutil.NewTestXRPCClient(t).
			Query(ts.Handler(spacehandler.ListWriters), params, &out)
		require.Equal(t, http.StatusOK, code)
		return out.Repos, out.Cursor
	}
	repos, before := list(url.Values{})
	require.Equal(t, []writerView{{"com.atproto.space.defs#repoWrite", owner.String()}}, repos)

	// Asking again from the returned cursor lists nothing and returns no
	// cursor, so a client that pages until the cursor is absent stops.
	repos, end := list(url.Values{"cursor": {before}})
	require.Empty(t, repos)
	require.Empty(t, end)

	var none struct{}
	code := httpx_testutil.NewTestXRPCClient(t).Procedure(
		ts.Handler(spacehandler.RemoveWriter),
		comatproto.ComAtprotoSpaceRemoveWriterInput{Space: uri.String(), Repo: owner.String()},
		&none,
	)
	require.Equal(t, http.StatusOK, code)

	// The removal is a new update after the previous space revision.
	repos, _ = list(url.Values{"cursor": {before}})
	require.Equal(t, []writerView{{"com.atproto.space.defs#repoRemoved", owner.String()}}, repos)

	// Removing a non-writer, or removing twice, changes nothing.
	for _, repo := range []syntax.DID{owner, "did:plc:stranger"} {
		code = httpx_testutil.NewTestXRPCClient(t).Procedure(
			ts.Handler(spacehandler.RemoveWriter),
			comatproto.ComAtprotoSpaceRemoveWriterInput{Space: uri.String(), Repo: repo.String()},
			&none,
		)
		require.Equal(t, http.StatusOK, code)
	}
	_, after := list(url.Values{})
	_, again := list(url.Values{})
	require.Equal(t, after, again)

	// The next authorized write adds the repo back.
	put()
	repos, _ = list(url.Values{})
	require.Equal(t, []writerView{{"com.atproto.space.defs#repoWrite", owner.String()}}, repos)
}

func TestServer_ListWritersPagesByLimit(t *testing.T) {
	cred := &authntest.Verifier{}
	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithVerifier(authn.ValidatorMethodSpaceCredential, cred),
	)
	store := ts.SpaceStore
	uri, err := store.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"paged-writers",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	cred.Caller = authn.SpaceCredential{Space: uri}
	writers := []syntax.DID{"did:plc:writera", "did:plc:writerb", "did:plc:writerc"}
	for _, did := range writers {
		_, _, err := store.PutRecord(t.Context(), uri, did, "network.habitat.note", "k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
		require.NoError(t, err)
	}

	// Page through with limit=2 until the cursor is absent, rejecting a
	// repeated cursor, as jetstream-spaces does.
	var got []string
	seen := map[string]bool{}
	cursor := ""
	for pages := 0; ; pages++ {
		require.Less(t, pages, 5, "listWriters never stopped paging")
		var out struct {
			Repos  []writerView `json:"repos"`
			Cursor string       `json:"cursor"`
		}
		params := url.Values{"space": {uri.String()}, "limit": {"2"}}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		code := httpx_testutil.NewTestXRPCClient(t).
			Query(ts.Handler(spacehandler.ListWriters), params, &out)
		require.Equal(t, http.StatusOK, code)
		require.LessOrEqual(t, len(out.Repos), 2)
		for _, repo := range out.Repos {
			got = append(got, repo.Repo)
		}
		if out.Cursor == "" {
			break
		}
		require.False(t, seen[out.Cursor], "repeated cursor %s", out.Cursor)
		seen[out.Cursor] = true
		cursor = out.Cursor
	}
	require.ElementsMatch(t, []string{
		writers[0].String(), writers[1].String(), writers[2].String(),
	}, got)
}
