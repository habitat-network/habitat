package space_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/search/searchtest"
	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestServer_SearchRecords(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithSearchIndex(searchtest.NewIndex(t)))
	ctx := t.Context()
	coll := syntax.NSID("network.habitat.note")

	// Search only surfaces collections the org configured, plus the defaults.
	_, err := ts.SpaceStore.CreateSpace(
		ctx,
		org,
		habitat_syntax.AtgrpMembersSpaceType,
		"self",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, ts.SearchConfig.Add(ctx, org, coll))

	// putIndexed writes a note and indexes it, as the indexer would, readable
	// by readers.
	putIndexedIn := func(
		coll syntax.NSID,
		space habitat_syntax.SpaceURI,
		rkey syntax.RecordKey,
		text string,
		readers ...syntax.DID,
	) string {
		value := map[string]any{"text": text}
		uri, _, err := ts.SpaceStore.PutRecord(ctx, space, owner, coll, rkey,
			spaces_testutil.MustMarshalRecord(t, value))
		require.NoError(t, err)
		require.NoError(t, ts.SearchIndex.Put(ctx, search.Document{
			URI:        uri,
			Space:      space,
			Repo:       owner,
			Collection: coll,
			Rev:        syntax.NewTIDNow(0),
			Text:       search.ExtractText(value),
			Access:     search.Access{Principals: search.Principals{Users: readers}},
		}))
		// searchRecords answers in the at:space/ form.
		return uri.AtSpace().String()
	}
	putIndexed := func(
		space habitat_syntax.SpaceURI,
		rkey syntax.RecordKey,
		text string,
		readers ...syntax.DID,
	) string {
		return putIndexedIn(coll, space, rkey, text, readers...)
	}
	readable, err := ts.SpaceStore.CreateSpace(
		ctx,
		org,
		groupTp,
		"search-readable",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	other, err := ts.SpaceStore.CreateSpace(
		ctx,
		org,
		groupTp,
		"search-other",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	// The caller reads the first space, so may name it in the space filter.
	require.NoError(t, ts.MemberManager.PutMember(
		ctx, readable, owner, memberspace.Member{Read: true},
	))
	readableURI := putIndexed(readable, "k1", "apple pie", owner)
	readableNote := putIndexed(readable, "k2", "apple crumble", owner)
	otherURI := putIndexed(other, "k1", "apple tart", "did:plc:someone")

	client := httpx_testutil.NewTestXRPCClient(t)
	search := func(params url.Values) (int, habitat.NetworkHabitatSpaceSearchRecordsOutput) {
		// Search one org at a time, unless the test names its own.
		if !params.Has("org") && !params.Has("space") {
			params.Set("org", org.String())
		}
		var out habitat.NetworkHabitatSpaceSearchRecordsOutput
		code := client.Query(ts.Handler(spacehandler.SearchRecords), params, &out)
		return code, out
	}
	uris := func(out habitat.NetworkHabitatSpaceSearchRecordsOutput) []string {
		got := []string{}
		for _, r := range out.Records {
			got = append(got, r.Uri)
		}
		return got
	}

	t.Run("searches what the caller can read", func(t *testing.T) {
		code, out := search(url.Values{"q": {"pie"}})
		require.Equal(t, http.StatusOK, code)
		require.Len(t, out.Records, 1)
		rec := out.Records[0]
		require.Equal(t, readableURI, rec.Uri)
		require.Equal(t, readable.AtSpace().String(), rec.Space)
		require.NotEmpty(t, rec.Cid)
		require.Equal(t, map[string]any{"text": "apple pie"}, rec.Value)
		require.Contains(t, rec.Snippet, "<mark>pie</mark>")

		code, out = search(url.Values{"q": {"apple"}})
		require.Equal(t, http.StatusOK, code)
		require.ElementsMatch(t, []string{readableURI, readableNote}, uris(out))
	})

	t.Run("snippet length", func(t *testing.T) {
		code, out := search(url.Values{"q": {"pie"}, "snippetLength": {"5"}})
		require.Equal(t, http.StatusOK, code)
		require.Len(t, out.Records, 1)

		for _, bad := range []string{"-1", "1001"} {
			code, _ = search(url.Values{"q": {"pie"}, "snippetLength": {bad}})
			require.Equal(t, http.StatusBadRequest, code, bad)
		}
	})

	t.Run("pages", func(t *testing.T) {
		code, out := search(url.Values{"q": {"apple"}, "limit": {"1"}})
		require.Equal(t, http.StatusOK, code)
		require.Len(t, out.Records, 1)
		require.NotEmpty(t, out.Cursor)
		first := out.Records[0].Uri

		code, out = search(url.Values{"q": {"apple"}, "limit": {"1"}, "cursor": {out.Cursor}})
		require.Equal(t, http.StatusOK, code)
		require.Len(t, out.Records, 1)
		require.NotEqual(t, first, out.Records[0].Uri)
		require.Empty(t, out.Cursor)
	})

	t.Run("filters by space, collection and repo", func(t *testing.T) {
		code, out := search(url.Values{
			"q":          {"apple"},
			"space":      {readable.String()},
			"collection": {coll.String()},
			"repo":       {owner.String()},
		})
		require.Equal(t, http.StatusOK, code)
		require.ElementsMatch(t, []string{readableURI, readableNote}, uris(out))

		code, out = search(url.Values{"q": {"apple"}, "collection": {"network.habitat.other"}})
		require.Equal(t, http.StatusOK, code)
		require.Empty(t, out.Records)
	})

	t.Run("only surfaces configured and default collections", func(t *testing.T) {
		hidden := syntax.NSID("network.habitat.hidden")
		hiddenURI := putIndexedIn(hidden, readable, "q1", "quince jelly", owner)
		defaultURI := putIndexedIn(
			searchconfig.DefaultCollections[0], readable, "q2", "quince jelly", owner,
		)

		// Unconfigured collections are left out; defaults are always in.
		code, out := search(url.Values{"q": {"quince"}})
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{defaultURI}, uris(out))

		// Configuring the collection surfaces it, and removing it hides it
		// again.
		require.NoError(t, ts.SearchConfig.Add(ctx, org, hidden))
		code, out = search(url.Values{"q": {"quince"}})
		require.Equal(t, http.StatusOK, code)
		require.ElementsMatch(t, []string{defaultURI, hiddenURI}, uris(out))

		require.NoError(t, ts.SearchConfig.Remove(ctx, org, hidden))
		code, out = search(url.Values{"q": {"quince"}})
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{defaultURI}, uris(out))
	})

	t.Run("searches one org at a time", func(t *testing.T) {
		var out habitat.NetworkHabitatSpaceSearchRecordsOutput
		code := client.Query(
			ts.Handler(spacehandler.SearchRecords),
			url.Values{"q": {"apple"}},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code, "org or space is required")

		code, out = search(url.Values{"q": {"apple"}, "org": {"did:plc:otherorg"}})
		require.Equal(t, http.StatusOK, code)
		require.Empty(t, out.Records)

		code, _ = search(url.Values{
			"q": {"apple"}, "org": {"did:plc:otherorg"}, "space": {readable.String()},
		})
		require.Equal(t, http.StatusBadRequest, code, "space owned by another org")
	})

	t.Run("scopes a space credential to its space", func(t *testing.T) {
		// Shares the first server's storage and index.
		credTS := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(ts.DB),
			handlers_testutil.WithFGA(ts.FGA),
			handlers_testutil.WithSpaceStore(ts.SpaceStore),
			handlers_testutil.WithSearchIndex(ts.SearchIndex),
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodSpaceCredential,
				&authntest.Verifier{Caller: authn.SpaceCredential{Space: other}},
			),
		)
		var out habitat.NetworkHabitatSpaceSearchRecordsOutput
		code := client.Query(
			credTS.Handler(spacehandler.SearchRecords),
			url.Values{"q": {"apple"}},
			&out,
		)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, []string{otherURI}, uris(out))
	})

	t.Run("refuses a space the caller cannot read", func(t *testing.T) {
		code, _ := search(url.Values{"q": {"apple"}, "space": {other.String()}})
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("a group session searches one space it reads", func(t *testing.T) {
		groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
		group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(
			ctx,
			atgrp.CreateGroupInput{
				Handle:  "searchers",
				Creator: owner,
				About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Searchers"},
			},
		)
		require.NoError(t, err)
		docs, err := groups.CreateSpace(ctx, group, groupTp, "docs", spaces.Policy{
			Type:   spaces.PolicyAtgrp,
			Grants: []spaces.AtgrpGrant{{Role: atgrp.AdminRole, Read: true}},
		})
		require.NoError(t, err)
		session := &authntest.Verifier{Caller: authn.GroupSession{
			Group:      group,
			Authorizer: owner,
			Scopes:     scope.Granted([]string{"space:*?authority=*&action=read"}, group),
		}}
		// Shares the first server's storage and index.
		groupTS := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(ts.DB),
			handlers_testutil.WithFGA(ts.FGA),
			handlers_testutil.WithHive(ts.Hive),
			handlers_testutil.WithSpaceStore(ts.SpaceStore),
			handlers_testutil.WithSearchIndex(ts.SearchIndex),
			handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
		)
		var out habitat.NetworkHabitatSpaceSearchRecordsOutput
		code := client.Query(
			groupTS.Handler(spacehandler.SearchRecords),
			url.Values{"q": {"apple"}, "org": {group.String()}},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code, "the whole group, unbounded by the member")

		code = client.Query(
			groupTS.Handler(spacehandler.SearchRecords),
			url.Values{"q": {"apple"}, "space": {docs.String()}},
			&out,
		)
		require.Equal(t, http.StatusOK, code)

		// Once the member who authorized the session leaves, it reads nothing.
		_, err = groups.CreateMembership(ctx, group, alice, []string{atgrp.AdminRole})
		require.NoError(t, err)
		require.NoError(t, groups.Leave(ctx, group, owner))
		code = client.Query(
			groupTS.Handler(spacehandler.SearchRecords),
			url.Values{"q": {"apple"}, "space": {docs.String()}},
			&out,
		)
		require.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("rejects bad params", func(t *testing.T) {
		for _, params := range []url.Values{
			{},
			{"q": {"apple"}, "limit": {"101"}},
			{"q": {"apple"}, "collection": {"not an nsid"}},
			{"q": {"apple"}, "space": {"not a space"}},
			{"q": {"apple"}, "cursor": {"junk"}},
		} {
			code, _ := search(params)
			require.Equal(t, http.StatusBadRequest, code, params)
		}
	})

	t.Run("is unsupported without an index", func(t *testing.T) {
		var out habitat.NetworkHabitatSpaceSearchRecordsOutput
		code := client.Query(handlers_testutil.NewTestServer(t).Handler(spacehandler.SearchRecords),
			url.Values{"q": {"apple"}}, &out)
		require.Equal(t, http.StatusNotImplemented, code)
	})
}
