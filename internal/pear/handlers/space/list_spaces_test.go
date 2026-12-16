package space_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func TestServer_ListSpaces(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	store := ts.SpaceStore

	uri, err := store.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"my-space",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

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

	var output comatproto.ComAtprotoSpaceListSpacesOutput
	code := httpx_testutil.NewTestXRPCClient(t).
		Query(ts.Handler(spacehandler.ListSpaces), url.Values{}, &output)

	require.Equal(t, http.StatusOK, code)
	require.Len(t, output.Spaces, 1)
	require.Equal(t, uri.AtSpace().String(), output.Spaces[0].Space)

	// com.atproto.space.listSpaces filters by spaceDid and names each space
	// `space`.
	listAtproto := func(spaceDid string) comatproto.ComAtprotoSpaceListSpacesOutput {
		t.Helper()
		client := httpx_testutil.NewTestXRPCClient(t)
		w := client.Do(ts.Handler(spacehandler.ListSpaces), httptest.NewRequest(http.MethodGet,
			"/xrpc/com.atproto.space.listSpaces?"+url.Values{"spaceDid": {spaceDid}}.Encode(),
			http.NoBody))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out comatproto.ComAtprotoSpaceListSpacesOutput
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}
	atproto := listAtproto(org.String())
	require.Len(t, atproto.Spaces, 1)
	require.Equal(t, uri.AtSpace().String(), atproto.Spaces[0].Space)
	require.Empty(t, listAtproto("did:plc:someoneelse").Spaces)
}
