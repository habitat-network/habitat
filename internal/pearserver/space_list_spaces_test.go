package pearserver_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestServer_ListSpaces(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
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
	code := httpx_testutil.NewTestXRPCClient(t).Query(ts.Server.ListSpaces, url.Values{}, &output)

	require.Equal(t, http.StatusOK, code)
	require.Len(t, output.Spaces, 1)
	require.Equal(t, uri.AtSpace().String(), output.Spaces[0].Space)

	// com.atproto.space.listSpaces filters by spaceDid and names each space
	// `space`.
	listAtproto := func(spaceDid string) comatproto.ComAtprotoSpaceListSpacesOutput {
		t.Helper()
		client := httpx_testutil.NewTestXRPCClient(t)
		w := client.Do(ts.Server.ListSpaces, httptest.NewRequest(http.MethodGet,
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

// A group session lists the group's ordinary spaces but never a bridged
// space or the host-reserved identity space: their types and count would
// reveal the group's connected sources to any app holding the session.
func TestServer_ListSpaces_GroupSessionHidesBridgedAndIdentitySpaces(t *testing.T) {
	ts := pearserver_testutil.NewTestServer(t)
	store := ts.SpaceStore
	group := syntax.DID("did:plc:listgroup")

	put := func(spaceType syntax.NSID, skey habitat_syntax.SpaceKey) habitat_syntax.SpaceURI {
		t.Helper()
		uri, err := store.CreateSpace(
			t.Context(), group, spaceType, skey,
			spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		_, _, err = store.PutRecord(t.Context(), uri, group,
			syntax.NSID("network.habitat.note"), "k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}))
		require.NoError(t, err)
		return uri
	}
	ordinary := put(groupTp, "docs")
	bridged := syntax.NSID("network.habitat.bridge.fake.room")
	put(bridged, "room")
	put(habitat_syntax.IdentitySpaceType, "self")

	session := &authntest.Verifier{Caller: authn.GroupSession{
		Group:      group,
		Authorizer: owner,
		Scopes:     scope.Granted([]string{"space:*?authority=*&action=read"}, group),
	}}
	groupTS := pearserver_testutil.NewTestServer(t,
		pearserver_testutil.WithDB(ts.DB),
		pearserver_testutil.WithFGA(ts.FGA),
		pearserver_testutil.WithHive(ts.Hive),
		pearserver_testutil.WithSpaceStore(ts.SpaceStore),
		pearserver_testutil.WithVerifier(authn.ValidatorMethodOAuth, session),
	)
	list := func(params url.Values) []string {
		t.Helper()
		var out comatproto.ComAtprotoSpaceListSpacesOutput
		code := httpx_testutil.NewTestXRPCClient(t).Query(groupTS.Server.ListSpaces, params, &out)
		require.Equal(t, http.StatusOK, code)
		got := make([]string, len(out.Spaces))
		for i, s := range out.Spaces {
			got[i] = s.Space
		}
		return got
	}

	require.Equal(t, []string{ordinary.AtSpace().String()}, list(url.Values{}))
	require.Equal(t, []string{ordinary.AtSpace().String()},
		list(url.Values{"spaceDid": {group.String()}}))
	require.Empty(t, list(url.Values{"spaceType": {bridged.String()}}))
	require.Empty(t, list(url.Values{"spaceType": {habitat_syntax.IdentitySpaceType.String()}}))
	require.Equal(t, []string{ordinary.AtSpace().String()},
		list(url.Values{"spaceType": {groupTp.String()}}))
}
