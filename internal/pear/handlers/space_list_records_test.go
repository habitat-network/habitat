package handlers_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

func TestServer_ListRecords(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	store := ts.SpaceStore

	uri, err := store.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"test",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))

	coll := syntax.NSID("network.habitat.note")
	_, _, err = store.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)
	_, _, err = store.PutRecord(
		t.Context(),
		uri,
		owner,
		coll,
		"k2",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
	)
	require.NoError(t, err)

	var output comatproto.ComAtprotoSpaceListRecordsOutput
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		ts.Handler(spacehandler.ListRecords),
		url.Values{
			"space": {
				uri.String(),
			}, "collection": {"network.habitat.note"}, "repo": {owner.String()},
		},
		&output,
	)

	require.Equal(t, http.StatusOK, code)
	require.Len(t, output.Records, 2)
	require.Equal(t, "k1", output.Records[0].Rkey)
	require.Equal(t, "k2", output.Records[1].Rkey)
}
