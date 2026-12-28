package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/scope"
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
	for _, method := range []syntax.NSID{
		"network.habitat.credential.listProviders",
		"network.habitat.credential.listConnections",
		"network.habitat.credential.disconnect",
		"network.habitat.credential.setShared",
	} {
		require.True(t, allows(plain, method), method)
	}
	for _, method := range []syntax.NSID{
		"network.habitat.credential.listClients",
		"network.habitat.credential.deleteClient",
	} {
		require.False(t, allows(plain, method), method)
		require.True(t, allows(creator, method), method)
	}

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

// A method added to what members get reaches the member roles that a group left
// as they were, and none that it took something from.
func TestStoreGrantMemberMethod(t *testing.T) {
	const added = "network.habitat.credential.setShared"
	held := []string{"network.habitat.mcp.search", "network.habitat.mcp.listServers"}
	all := RPCPermission(held...)
	for name, tc := range map[string]struct {
		permissions []string
		want        []string
	}{
		"as it was": {
			[]string{"space:com.example.notes", all},
			[]string{"space:com.example.notes", all, RPCPermission(added)},
		},
		"held in parts": {
			[]string{RPCPermission(held[0]), RPCPermission(held[1])},
			[]string{RPCPermission(held[0]), RPCPermission(held[1]), RPCPermission(added)},
		},
		"without one": {[]string{RPCPermission(held[0])}, []string{RPCPermission(held[0])}},
		"for one audience": {
			[]string{"rpc?lxm=" + held[0] + "&lxm=" + held[1] + "&aud=did:web:pear.example"},
			[]string{"rpc?lxm=" + held[0] + "&lxm=" + held[1] + "&aud=did:web:pear.example"},
		},
		"with nothing": {nil, nil},
		"with it": {
			[]string{RPCPermission(append(held, added)...)},
			[]string{RPCPermission(append(held, added)...)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, repo := testGroupStore(t)
			putTestRole(t, repo, MemberRole, atgrp_api.OrgAtgrpRole{
				DisplayName: "Members", Default: true, Permissions: tc.permissions,
			})
			admin, err := s.getRole(t.Context(), testGroup, AdminRole)
			require.NoError(t, err)
			for range 2 {
				require.NoError(t, s.GrantMemberMethod(t.Context(), testGroup, added, held))
			}
			member, err := s.getRole(t.Context(), testGroup, MemberRole)
			require.NoError(t, err)
			require.Equal(t, atgrp_api.OrgAtgrpRole{
				LexiconTypeID: RoleCollection, DisplayName: "Members", Default: true,
				Permissions: tc.want,
			}, member)
			after, err := s.getRole(t.Context(), testGroup, AdminRole)
			require.NoError(t, err)
			require.Equal(t, admin, after)
		})
	}
}

// A group made before role policies gets the admin role's policy, once: one
// that was removed returns, and one a group emptied stays empty.
func TestGrantBuiltinMethodsAddsAdminCredentialPolicy(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	require.NoError(t, repo.DeleteRecord(
		ctx, MembersSpace(testGroup), testGroup, CredentialRolePolicyCollection, AdminRole))
	_, ok := storedPolicy(t, repo, AdminRole)
	require.False(t, ok)

	for range 2 {
		require.NoError(t, s.GrantBuiltinMethods(ctx, testGroup))
	}
	got, ok := storedPolicy(t, repo, AdminRole)
	require.True(t, ok)
	require.Equal(t, []string{AdminCredentialPolicy}, got)

	putTestPolicy(t, repo, AdminRole)
	require.NoError(t, s.GrantBuiltinMethods(ctx, testGroup))
	got, ok = storedPolicy(t, repo, AdminRole)
	require.True(t, ok)
	require.Empty(t, got)
}

// An admin role written while role policies had their own methods still
// names them. They are served by nothing now: the role loads, can still be
// edited, and the permission grants nothing else.
func TestStoreRetiredMethodPermissionIsInert(t *testing.T) {
	s, repo := canonicalMembers(t)
	ctx := t.Context()
	retired := RPCPermission(
		"network.habitat.credential.putRolePolicy",
		"network.habitat.credential.deleteRolePolicy",
		"network.habitat.credential.listRolePolicies",
	)
	putTestRole(t, repo, AdminRole, atgrp_api.OrgAtgrpRole{
		DisplayName: "Admin",
		CanAssign:   []string{wildcard},
		Permissions: append(adminPermissions(), retired),
	})

	access, err := s.LoadAccess(ctx, testGroup, creator)
	require.NoError(t, err)
	require.Contains(t, access.Roles, AdminRole)
	allowed, err := s.AllowsMethod(ctx, testGroup, creator, "network.habitat.llm.addConnection")
	require.NoError(t, err)
	require.True(t, allowed)
	require.True(t, allowsCredential(t, s, creator, "adp.com", "c1", scope.CredentialManage))

	require.NoError(t, runGroupWrites(t, s, creator, []string{memberAdminScope},
		roleWrite(t, AdminRole, atgrp_api.OrgAtgrpRole{
			DisplayName: "Administrators",
			CanAssign:   []string{wildcard},
			Permissions: append(adminPermissions(), retired),
		})))
}
