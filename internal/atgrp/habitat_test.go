package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
)

func TestStoreAllowsMethod(t *testing.T) {
	p, store, _ := newProvisioner(t)
	ctx := t.Context()
	group, err := p.CreateGroup(ctx, CreateGroupInput{
		Handle:  "gardeners",
		Creator: creator,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Gardeners"},
	})
	require.NoError(t, err)
	plain := syntax.DID("did:plc:plain")
	_, err = store.CreateMembership(ctx, group, plain, []string{MemberRole})
	require.NoError(t, err)

	for _, tc := range []struct {
		name   string
		actor  syntax.DID
		method syntax.NSID
		want   bool
	}{
		{"an admin configures LLM connections", creator, "network.habitat.llm.addConnection", true},
		{"an admin configures MCP servers", creator, "network.habitat.mcp.addServer", true},
		{"an admin holds no unrelated method", creator, "com.example.unrelated", false},
		{"a plain member configures nothing", plain, "network.habitat.llm.addConnection", false},
		{"a plain member uses what is configured", plain, "network.habitat.mcp.listServers", true},
		{"a plain member lists LLM connections", plain, "network.habitat.llm.listConnections", true},
		{
			"a plain member calls the relationship methods",
			plain, "network.habitat.relationship.setUserRelation", true,
		},
		{"a non-member uses nothing", "did:plc:stranger", "network.habitat.mcp.listServers", false},
		{"a non-member configures nothing", "did:plc:stranger", "network.habitat.mcp.addServer", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed, err := store.AllowsMethod(ctx, group, tc.actor, tc.method)
			require.NoError(t, err)
			require.Equal(t, tc.want, allowed)
		})
	}
}

// A group made before its roles granted Habitat's methods is given them, once,
// without disturbing what its roles otherwise hold.
func TestStoreGrantBuiltinMethods(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	const plain = syntax.DID("did:plc:plain")
	admit(t, s, plain, MemberRole)
	allows := func(actor syntax.DID, method syntax.NSID) bool {
		t.Helper()
		allowed, err := s.AllowsMethod(ctx, testGroup, actor, method)
		require.NoError(t, err)
		return allowed
	}

	// The roles as they were first created.
	putTestRole(t, repo, AdminRole, atgrp_api.OrgAtgrpRole{
		DisplayName: "Admin",
		CanAssign:   []string{wildcard},
		Permissions: []string{adminSpacePermissions, configurePermission()},
	})
	putTestRole(t, repo, MemberRole, atgrp_api.OrgAtgrpRole{
		DisplayName: "Members", Default: true, Permissions: []string{"space:com.example.notes"},
	})
	require.False(t, allows(plain, "network.habitat.mcp.listServers"))

	for range 2 {
		require.NoError(t, s.GrantBuiltinMethods(ctx, testGroup))
	}
	require.True(t, allows(plain, "network.habitat.mcp.listServers"))
	require.True(t, allows(plain, "network.habitat.relationship.listRelations"))
	require.False(t, allows(plain, "network.habitat.mcp.addServer"))
	require.True(t, allows(creator, "network.habitat.mcp.addServer"))

	member, err := s.getRole(ctx, testGroup, MemberRole)
	require.NoError(t, err)
	require.Equal(t, "Members", member.DisplayName)
	require.True(t, member.Default)
	require.Equal(t, []string{"space:com.example.notes", memberPermission()}, member.Permissions)
	admin, err := s.getRole(ctx, testGroup, AdminRole)
	require.NoError(t, err)
	require.Equal(
		t, []string{adminSpacePermissions, configurePermission(), memberPermission()},
		admin.Permissions,
	)
}

// A group made before members could link source accounts is given the bridge
// account-link methods for every member.
func TestGrantBuiltinMethodsAddsBridgeMethods(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	const plain = syntax.DID("did:plc:plain")
	admit(t, s, plain, MemberRole)
	// The member role as it was before the bridge methods existed.
	putTestRole(t, repo, MemberRole, atgrp_api.OrgAtgrpRole{
		DisplayName: "Members", Default: true,
		Permissions: []string{RPCPermission(
			"network.habitat.llm.listConnections",
			"network.habitat.mcp.debug",
			"network.habitat.mcp.disconnectServer",
			"network.habitat.mcp.listServers",
			"network.habitat.mcp.search",
			"network.habitat.mcp.startAuthorization",
		)},
	})
	methods := []syntax.NSID{
		"network.habitat.bridge.startAccountLink",
		"network.habitat.bridge.unlinkAccount",
		"network.habitat.bridge.listAccountLinks",
	}
	for _, method := range methods {
		allowed, err := s.AllowsMethod(ctx, testGroup, plain, method)
		require.NoError(t, err)
		require.False(t, allowed, method)
	}

	require.NoError(t, s.GrantBuiltinMethods(ctx, testGroup))
	for _, method := range methods {
		allowed, err := s.AllowsMethod(ctx, testGroup, plain, method)
		require.NoError(t, err)
		require.True(t, allowed, method)
		allowed, err = s.AllowsMethod(ctx, testGroup, creator, method)
		require.NoError(t, err)
		require.True(t, allowed, method)
	}
}

// GrantMethods gives a role only the methods it lacks, one permission for
// them, and never gives back what an admin took away.
func TestStoreGrantMethods(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	const plain = syntax.DID("did:plc:plain")
	admit(t, s, plain, MemberRole)
	stripped := RPCPermission(RelationshipMethods...)
	// An admin took the MCP methods away from members, and members already
	// hold one of the methods granted.
	putTestRole(t, repo, MemberRole, atgrp_api.OrgAtgrpRole{
		DisplayName: "Members", Default: true,
		Permissions: []string{stripped, RPCPermission("network.habitat.bridge.listAccountLinks")},
	})
	putTestRole(t, repo, AdminRole, atgrp_api.OrgAtgrpRole{
		DisplayName: "Admin", CanAssign: []string{wildcard},
		Permissions: []string{adminSpacePermissions},
	})

	for range 2 {
		require.NoError(t, s.GrantMethods(ctx, testGroup, BridgeLinkMethods))
	}
	member, err := s.getRole(ctx, testGroup, MemberRole)
	require.NoError(t, err)
	require.Equal(t, []string{
		stripped,
		RPCPermission("network.habitat.bridge.listAccountLinks"),
		RPCPermission(
			"network.habitat.bridge.startAccountLink", "network.habitat.bridge.unlinkAccount",
		),
	}, member.Permissions)
	admin, err := s.getRole(ctx, testGroup, AdminRole)
	require.NoError(t, err)
	require.Equal(t,
		[]string{adminSpacePermissions, RPCPermission(BridgeLinkMethods...)}, admin.Permissions)
	for _, actor := range []syntax.DID{plain, creator} {
		for _, method := range BridgeLinkMethods {
			allowed, err := s.AllowsMethod(ctx, testGroup, actor, syntax.NSID(method))
			require.NoError(t, err)
			require.True(t, allowed, method)
		}
	}
	allowed, err := s.AllowsMethod(ctx, testGroup, plain, "network.habitat.mcp.listServers")
	require.NoError(t, err)
	require.False(t, allowed)
}
