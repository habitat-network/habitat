package migrations

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// Every group's members get the bridge discovery method, and nothing an
// admin took away comes back.
func TestGrantBridgeDiscoveryMethods(t *testing.T) {
	ctx := t.Context()
	d := db_testutil.NewDB(t)
	require.NoError(t, Run(ctx, PearMigrationContext{DB: d}))
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	mc := PearMigrationContext{DB: d, Spaces: store}
	groups := atgrp.NewStore(d, store)

	const member = syntax.DID("did:plc:member")
	// stripped's admin took the MCP and LLM methods from its members; bare's
	// member role never held any method.
	const stripped, bare = syntax.DID("did:plc:stripped"), syntax.DID("did:plc:bare")
	memberPermissions := map[syntax.DID][]string{
		stripped: {atgrp.RPCPermission(atgrp.RelationshipMethods...)},
		bare:     nil,
	}
	for group, permissions := range memberPermissions {
		_, err := store.CreateSpace(ctx, group, atgrp.MembersSpaceType, "self",
			spaces.Policy{Type: spaces.PolicyRelationSpace})
		require.NoError(t, err)
		require.NoError(t, groups.Bootstrap(ctx, group, member))
		_, _, err = store.PutRecord(
			ctx, atgrp.MembersSpace(group), group, atgrp.RoleCollection, atgrp.MemberRole,
			spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{
				DisplayName: "Member", Default: true, Permissions: permissions,
			}),
		)
		require.NoError(t, err)
	}
	const plain = syntax.DID("did:plc:plain")
	for group := range memberPermissions {
		_, err := groups.CreateMembership(ctx, group, plain, []string{atgrp.MemberRole})
		require.NoError(t, err)
	}
	allows := func(group, actor syntax.DID, method string) bool {
		t.Helper()
		allowed, err := groups.AllowsMethod(ctx, group, actor, syntax.NSID(method))
		require.NoError(t, err)
		return allowed
	}
	roles := func() map[syntax.DID][]any {
		t.Helper()
		out := map[syntax.DID][]any{}
		for group := range memberPermissions {
			for _, id := range []string{atgrp.MemberRole, atgrp.AdminRole} {
				record, err := store.GetRecord(ctx, atgrp.MembersSpace(group), group,
					atgrp.RoleCollection, syntax.RecordKey(id))
				require.NoError(t, err)
				out[group] = append(out[group], record.Value)
			}
		}
		return out
	}

	require.NoError(t, grantBridgeDiscoveryMethods(ctx, mc))
	after := roles()
	require.NoError(t, grantBridgeDiscoveryMethods(ctx, mc))
	require.Equal(t, after, roles(), "a second run changed a role")

	for group := range memberPermissions {
		for _, method := range atgrp.BridgeDiscoveryMethods {
			require.True(t, allows(group, plain, method), group, method)
		}
		require.False(t, allows(group, plain, "network.habitat.mcp.listServers"), group)
	}
	require.True(t, allows(stripped, plain, "network.habitat.relationship.setUserRelation"))
}
