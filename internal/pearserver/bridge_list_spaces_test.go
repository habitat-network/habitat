package pearserver_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	"github.com/habitat-network/habitat/internal/utils"
)

// listBed is a test server whose caller is a member of a group with a
// connection and two bridged spaces of different types, both readable by
// every member.
type listBed struct {
	verifier *authntest.Verifier
	ts       *pearserver_testutil.TestServer
	client   *httpx_testutil.TestXRPCClient
	group    string
	conn     bridge.Connection
	kit      *bridge.Kit
}

func newListBed(
	t *testing.T, caller authn.Caller, method authn.ValidatorMethod,
	opts ...utils.Opt[pearserver_testutil.TestServer],
) *listBed {
	t.Helper()
	registry := bridge.NewRegistry()
	registry.Register(bridgetest.SourceName, func(bridge.Connection) (bridge.Connector, error) {
		return bridgetest.NewFakeConnector(bridgetest.NewSource()), nil
	})
	verifier := &authntest.Verifier{Caller: caller}
	ts := pearserver_testutil.NewTestServer(t, append([]utils.Opt[pearserver_testutil.TestServer]{
		pearserver_testutil.WithVerifier(method, verifier),
		pearserver_testutil.WithBridge(registry),
	}, opts...)...)
	b := &listBed{verifier: verifier, ts: ts, client: httpx_testutil.NewTestXRPCClient(t)}
	b.group = newTestGroup(t, ts, "acme", admin)
	admitToGroup(t, ts, b.group, alice)
	var err error
	b.conn, err = ts.Bridge.CreateConnection(
		t.Context(), syntax.DID(b.group), bridgetest.SourceName, "fake", nil, nil,
		bridge.ConnectionOptions{},
	)
	require.NoError(t, err)
	_, err = ts.Bridge.Enable(t.Context(), b.conn.ID)
	require.NoError(t, err)
	b.kit = bridge.NewKit(
		ts.BridgeDeps, b.conn, []syntax.NSID{bridgetest.ChannelType, bridgetest.FolderType},
		&bridgetest.Fence{}, time.Now().Add(time.Hour),
	)
	return b
}

func (b *listBed) create(t *testing.T, typ syntax.NSID, key string) string {
	t.Helper()
	uri, err := b.kit.Spaces().Create(t.Context(), typ, key, spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: atgrp.MemberRole, Read: true}},
	}, bridge.SpaceInfo{Name: key, URL: "https://fake.test/" + key})
	require.NoError(t, err)
	return uri.String()
}

func (b *listBed) list(
	params url.Values,
) (int, habitat.NetworkHabitatBridgeListSpacesOutput, xrpcError) {
	var out habitat.NetworkHabitatBridgeListSpacesOutput
	var errBody xrpcError
	code := b.client.Query(b.ts.Server.ListBridgeSpaces, params, &out)
	if code != http.StatusOK {
		b.client.Query(b.ts.Server.ListBridgeSpaces, params, &errBody)
	}
	return code, out, errBody
}

func serviceAs(did syntax.DID) (authn.Caller, authn.ValidatorMethod) {
	return authn.Service{DID: did}, authn.ValidatorMethodServiceAuth
}

func TestBridgeListSpaces(t *testing.T) {
	caller, method := serviceAs(alice)
	b := newListBed(t, caller, method)
	room := b.create(t, bridgetest.ChannelType, "room")
	b.create(t, bridgetest.FolderType, "docs")

	code, out, _ := b.list(
		url.Values{"group": {b.group}, "spaceType": {bridgetest.ChannelType.String()}},
	)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out.Spaces, 1)
	require.Equal(t, room, out.Spaces[0].Space)
	require.Equal(t, bridgetest.ChannelType.String(), out.Spaces[0].SpaceType)
	require.Equal(t, string(b.conn.ID), out.Spaces[0].Connection)
	require.Equal(t, bridgetest.SourceName, out.Spaces[0].Source)
	require.Equal(t, "https://fake.test/room", out.Spaces[0].Url)

	code, out, _ = b.list(url.Values{"group": {b.group}, "limit": {"1"}})
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out.Spaces, 1)
	require.NotEmpty(t, out.Cursor, "a full page returns the cursor to the next")
	code, out2, _ := b.list(url.Values{"group": {b.group}, "cursor": {out.Cursor}, "limit": {"5"}})
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out2.Spaces, 1)
	require.NotEqual(t, out.Spaces[0].Space, out2.Spaces[0].Space)

	code, _, e := b.list(url.Values{"group": {b.group}, "cursor": {"!!"}})
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "InvalidCursor", e.Name)
	code, _, _ = b.list(url.Values{"group": {b.group}, "limit": {"101"}})
	require.Equal(t, http.StatusBadRequest, code)
}

func TestBridgeListSpacesScopeFilter(t *testing.T) {
	caller := authn.Account{
		DID: alice,
		Scopes: scope.Granted([]string{
			"rpc:network.habitat.bridge.listSpaces?aud=*",
			"space:" + bridgetest.ChannelType.String() + "?authority=*&action=read",
		}, alice),
	}
	b := newListBed(t, caller, authn.ValidatorMethodOAuth)
	room := b.create(t, bridgetest.ChannelType, "room")
	b.create(t, bridgetest.FolderType, "docs")

	code, out, _ := b.list(url.Values{"group": {b.group}})
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out.Spaces, 1)
	require.Equal(t, room, out.Spaces[0].Space)
}

func TestBridgeListSpacesRejectsGroupSession(t *testing.T) {
	caller, method := serviceAs(alice)
	b := newListBed(t, caller, method)
	b.create(t, bridgetest.ChannelType, "room")
	group := syntax.DID(b.group)
	b.verifier.Caller = authn.GroupSession{
		Group: group, Authorizer: alice,
		Scopes: scope.Granted([]string{"space:*?authority=*&action=read"}, group),
	}

	code, out, e := b.list(url.Values{"group": {b.group}})
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "InvalidRequest", e.Name)
	require.Empty(t, out.Spaces)
}

func TestBridgeListSpacesNonMember(t *testing.T) {
	caller, method := serviceAs(bob)
	b := newListBed(t, caller, method)
	b.create(t, bridgetest.ChannelType, "room")

	code, out, e := b.list(url.Values{"group": {b.group}})
	require.Equal(t, http.StatusUnauthorized, code)
	require.Empty(t, out.Spaces)
	// The same answer as for a group that does not exist.
	code2, _, e2 := b.list(url.Values{"group": {"did:plc:nosuchgroup"}})
	require.Equal(t, code, code2)
	require.Equal(t, e, e2)
}

// stripMemberRole rewrites the group's member role without the listSpaces
// method, keeping every other permission it grants.
func stripMemberRole(t *testing.T, b *listBed) {
	t.Helper()
	ctx, group := t.Context(), syntax.DID(b.group)
	members := atgrp.MembersSpace(group)
	rec, err := b.ts.SpaceStore.GetRecord(
		ctx, members, group, atgrp.RoleCollection, syntax.RecordKey(atgrp.MemberRole),
	)
	require.NoError(t, err)
	raw, err := json.Marshal(rec.Value)
	require.NoError(t, err)
	var role atgrp_api.OrgAtgrpRole
	require.NoError(t, json.Unmarshal(raw, &role))
	kept := slices.DeleteFunc(slices.Clone(atgrp.MemberMethods), func(m string) bool {
		return slices.Contains(atgrp.BridgeDiscoveryMethods, m)
	})
	role.Permissions = []string{atgrp.RPCPermission(kept...)}
	_, _, err = b.ts.SpaceStore.PutRecord(ctx, members, group, atgrp.RoleCollection,
		syntax.RecordKey(atgrp.MemberRole), spaces_testutil.MustMarshalRecord(t, role))
	require.NoError(t, err)
}

func TestBridgeListSpacesRefusesMemberWhoseRoleLacksTheMethod(t *testing.T) {
	caller, method := serviceAs(alice)
	b := newListBed(t, caller, method)
	b.create(t, bridgetest.ChannelType, "room")
	code, out, _ := b.list(url.Values{"group": {b.group}})
	require.Equal(t, http.StatusOK, code)
	require.Len(t, out.Spaces, 1)

	stripMemberRole(t, b)
	code, out, _ = b.list(url.Values{"group": {b.group}})
	require.Equal(t, http.StatusUnauthorized, code)
	require.Empty(t, out.Spaces)
}

// A token lacking the method's rpc: scope is refused once pear enforces
// personal sessions' scopes. Pear does not yet ([authn.EnforceAccountScopes]
// is off), and then the member's roles alone decide.
func TestBridgeListSpacesRefusesTokenWithoutTheRPCScope(t *testing.T) {
	caller := authn.Account{
		DID:    alice,
		Scopes: scope.Granted([]string{"space:*?authority=*&action=read"}, alice),
	}
	for _, enforced := range []bool{true, false} {
		t.Run(map[bool]string{true: "enforced", false: "not enforced"}[enforced],
			func(t *testing.T) {
				var opts []utils.Opt[pearserver_testutil.TestServer]
				if enforced {
					opts = append(opts, pearserver_testutil.WithEnforcedAccountScopes())
				}
				b := newListBed(t, caller, authn.ValidatorMethodOAuth, opts...)
				b.create(t, bridgetest.ChannelType, "room")

				code, out, _ := b.list(url.Values{"group": {b.group}})
				if enforced {
					require.Equal(t, http.StatusUnauthorized, code)
					require.Empty(t, out.Spaces)
					return
				}
				require.Equal(t, http.StatusOK, code)
				require.Len(t, out.Spaces, 1)
			})
	}
}
