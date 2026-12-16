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
	"github.com/habitat-network/habitat/internal/search/searchtest"
	"github.com/habitat-network/habitat/internal/searchconfig"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// TestSearchRecordsFollowsSpaceRelations searches what pear's own indexer
// made: a group's members read a docs space through a space relation to the
// group's members space, and stop finding its records when they leave the
// group or the relation is removed.
func TestSearchRecordsFollowsSpaceRelations(t *testing.T) {
	oauth := &authntest.Verifier{Caller: authn.Account{DID: owner}}
	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithSearchIndex(searchtest.NewIndex(t)),
		handlers_testutil.WithSearchIndexing(),
		handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, oauth),
	)
	ctx := t.Context()
	bob := syntax.DID("did:plc:bob")

	groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
	group, err := atgrp.NewProvisioner(ts.DB, ts.SpaceStore, ts.Hive).CreateGroup(ctx,
		atgrp.CreateGroupInput{
			Handle:  "readers",
			Creator: owner,
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Readers"},
		})
	require.NoError(t, err)
	// Confirmed members, with the group's default role.
	require.NoError(t, groups.Admit(ctx, group, alice))
	require.NoError(t, groups.Admit(ctx, group, bob))

	// The docs space grants read to whoever reads the members space: the
	// group's members, by role.
	docs, err := ts.SpaceStore.CreateSpace(ctx, group, docsTp, "handbook",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	_, _, err = ts.SpaceStore.PutRecord(ctx, docs, group,
		habitat_syntax.SpaceRelationCollection, "members",
		spaces_testutil.MustMarshalRecord(t, map[string]any{
			"subject":       atgrp.MembersSpace(group).String(),
			"subjectAccess": "read",
			"access":        []any{"read"},
		}))
	require.NoError(t, err)
	// A collection search always surfaces, so the test needn't configure one.
	coll := searchconfig.DefaultCollections[0]
	_, _, err = ts.SpaceStore.PutRecord(ctx, docs, group, coll, "welcome",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "welcome aboard"}))
	require.NoError(t, err)
	ts.WaitForSearch(t)

	client := httpx_testutil.NewTestXRPCClient(t)
	searchAs := func(caller syntax.DID) []string {
		t.Helper()
		oauth.Caller = authn.Account{DID: caller}
		var out habitat.NetworkHabitatSpaceSearchRecordsOutput
		code := client.Query(ts.Handler(spacehandler.SearchRecords),
			url.Values{"q": {"welcome"}, "org": {group.String()}}, &out)
		require.Equal(t, http.StatusOK, code)
		got := []string{}
		for _, r := range out.Records {
			got = append(got, r.Uri)
		}
		return got
	}
	require.Len(t, searchAs(alice), 1, "a member reads through the space relation")
	require.Len(t, searchAs(bob), 1)

	// Roles resolve when searching, so leaving the group takes effect at once.
	require.NoError(t, groups.DeleteMembership(ctx, group, alice))
	require.Empty(t, searchAs(alice))

	// Removing the relation reindexes the space's documents.
	require.NoError(t, ts.SpaceStore.DeleteRecord(ctx, docs, group,
		habitat_syntax.SpaceRelationCollection, "members"))
	ts.WaitForSearch(t)
	require.Empty(t, searchAs(bob))
}
