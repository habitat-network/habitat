package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestSessionPermissionsAreTokenAndLiveRolesTogether(t *testing.T) {
	s, repo := canonicalMembers(t)
	ctx := t.Context()
	// A member role that grants nothing group-wide, so the member holds only
	// what each space's policy grants.
	putTestRole(t, repo, MemberRole, atgrp_api.OrgAtgrpRole{DisplayName: "Member", Default: true})
	admit(t, s, member, MemberRole)
	members := MembersSpace(testGroup)
	docs, err := s.CreateSpace(ctx, testGroup, docsType, "docs", spaces.Policy{
		Type: spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{
			Role: MemberRole, Read: true,
			Permissions: []string{"space:" + docsType.String() + "?action=read"},
		}},
	})
	require.NoError(t, err)
	unmade := habitat_syntax.ConstructSpaceURI(testGroup, docsType, "unmade")
	foreign := habitat_syntax.ConstructSpaceURI("did:plc:elsewhere", docsType, "docs")

	token := func(raws ...string) scope.Set { return scope.Granted(raws, testGroup) }
	full := token(
		"space:*?authority=*&collection=*&manage=create&manage=update&manage=delete",
		RPCPermission(ConfigureMethods...),
	)
	held := func(authorizer syntax.DID, tok scope.Set, space habitat_syntax.SpaceURI) scope.Set {
		t.Helper()
		got, err := s.SessionPermissions(ctx, testGroup, authorizer, tok, space)
		require.NoError(t, err)
		return got
	}
	method := scope.RPC{Method: scope.Selector(ConfigureMethods[0]), Aud: scope.Any}

	t.Run("an admin holds what the token carries, in the group's spaces", func(t *testing.T) {
		got := held(creator, full, docs)
		require.Equal(t, scope.ReadAll, got.ReadAccess(docs))
		require.True(t, got.WritesIn(docs))
		require.True(t, got.AllowsManage(docs, scope.ActionDelete))
		require.True(t, got.AllowsManage(unmade, scope.ActionCreate))
		require.True(t, got.Allows(method))
		require.False(t, got.IsAll())
		// The admin role names the group's own spaces only.
		require.Equal(t, scope.ReadNone, held(creator, full, foreign).ReadAccess(foreign))
	})

	t.Run("a token narrows an admin", func(t *testing.T) {
		got := held(creator, token("space:*?action=read"), docs)
		require.Equal(t, scope.ReadAll, got.ReadAccess(docs))
		require.False(t, got.WritesIn(docs))
		require.False(t, got.AllowsManage(docs, scope.ActionDelete))
		require.False(t, got.Allows(method))
		require.Empty(t, held(creator, token("atproto"), docs).Scopes())
	})

	t.Run("a member holds a space's grants only in that space", func(t *testing.T) {
		got := held(member, full, docs)
		require.Equal(t, scope.ReadAll, got.ReadAccess(docs))
		require.False(t, got.WritesIn(docs))
		require.False(t, got.AllowsManage(docs, scope.ActionUpdate))
		require.False(t, got.Allows(method))
		// Group-wide, and in a space that grants the role nothing or is not
		// made yet, the member role holds nothing.
		require.Empty(t, held(member, full, "").Scopes())
		require.Empty(t, held(member, full, members).Scopes())
		require.Empty(t, held(member, full, unmade).Scopes())
	})

	t.Run("no live member, no permissions", func(t *testing.T) {
		require.NoError(t, s.Leave(ctx, testGroup, member))
		for name, authorizer := range map[string]syntax.DID{
			"left":             member,
			"never a member":   "did:plc:stranger",
			"no authorizer":    "",
			"the group itself": testGroup,
		} {
			require.Empty(t, held(authorizer, full, docs).Scopes(), name)
			require.Empty(t, held(authorizer, full, "").Scopes(), name)
		}
	})
}
