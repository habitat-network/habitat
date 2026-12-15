package atgrp

import (
	"github.com/bluesky-social/indigo/atproto/syntax"
	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const bridgedType = "network.habitat.bridge.fake.room"

// bridgedSpace creates a bridged space in testGroup through the lower-level
// store, as the bridge kit will, and has the group write a record to it so
// group-wide walks would list it.
func bridgedSpace(
	t *testing.T, repo *spaces.Store, policy spaces.Policy,
) habitat_syntax.SpaceURI {
	t.Helper()
	ctx := t.Context()
	uri, err := repo.CreateSpace(ctx, testGroup, bridgedType, "room", spaces.Policy{
		Type: spaces.PolicyRelationSpace,
	})
	require.NoError(t, err)
	require.NoError(t, spaces.SetGroupSpacePolicy(ctx, repo, uri, policy))
	_, _, err = repo.PutRecord(
		ctx, uri, testGroup, "org.example.post", "one",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"n": 1}),
	)
	require.NoError(t, err)
	return uri
}

func TestAuthorizeGroupScopesSkipsBridgedSpaces(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	group := testGroup
	// Were the space not skipped, this grant would add a scope naming it for
	// the admin's role.
	uri := bridgedSpace(t, repo, spaces.Policy{
		Type: spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{
			Role: AdminRole, Read: true,
			Permissions: []string{"space:*?collection=org.example.post&action=update"},
		}},
	})
	listed, err := repo.ListSpaces(ctx, testGroup, &group, nil)
	require.NoError(t, err)
	require.Contains(t, listed, uri, "the group's walk would see the bridged space")

	requested := []string{"atproto", "space:*?collection=*&action=read&action=create&action=update"}
	scopes, err := s.AuthorizeGroupScopes(ctx, testGroup, creator, requested)
	require.NoError(t, err)
	for _, got := range scopes {
		require.NotContains(t, got, bridgedType)
	}
	require.Contains(t, scopes, "atproto")
	require.Contains(t, scopes, "space:*?action=read")
	require.Contains(t, scopes, "space:*?action=create&collection=%2A")
}

func TestGroupSpaceWritesRejectBridgeType(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	policy := spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: AdminRole, Read: true, Write: true}},
	}
	token := scope.Granted([]string{
		"space:*?authority=*&collection=*&action=create&action=update&action=delete" +
			"&manage=create&manage=update&manage=delete",
	}, testGroup)

	t.Run("create", func(t *testing.T) {
		_, err := s.CreateSpaceAs(ctx, testGroup, creator, token, bridgedType, "made", policy)
		require.ErrorIs(t, err, spaces.ErrReservedSpace)
		exists, err := repo.CheckSpaceExists(
			ctx, habitat_syntax.ConstructSpaceURI(testGroup, bridgedType, "made").AtSpace(),
		)
		require.NoError(t, err)
		require.False(t, exists)
	})

	uri := bridgedSpace(t, repo, policy)
	t.Run("update policy", func(t *testing.T) {
		err := s.UpdateSpacePolicyAs(ctx, uri, creator, token, spaces.Policy{
			Type: spaces.PolicyAtgrp, PublicRead: true,
		})
		require.ErrorIs(t, err, spaces.ErrReservedSpace)
	})
	t.Run("group record writes", func(t *testing.T) {
		_, err := s.ApplyGroupWrites(ctx, uri, creator, token, []spaces.Write{{
			Action: spaces.WriteCreate, Collection: "org.example.post", Rkey: "two",
			Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"n": 2}),
		}})
		require.ErrorIs(t, err, spaces.ErrReservedSpace)
		collection := syntax.NSID("org.example.post")
		records, err := repo.ListRecords(ctx, uri, testGroup, &collection)
		require.NoError(t, err)
		require.Len(t, records, 1, "only the record the host wrote")
	})
	t.Run("delete", func(t *testing.T) {
		require.ErrorIs(t, s.DeleteSpaceAs(ctx, uri, creator, token), spaces.ErrReservedSpace)
		exists, err := repo.CheckSpaceExists(ctx, uri.AtSpace())
		require.NoError(t, err)
		require.True(t, exists)
	})
}

const bridgeRole = "bridge-abcdefghijklmnop-staff"

func TestGroupSessionCannotWriteBridgeRoleRecords(t *testing.T) {
	s, repo := canonicalMembers(t)
	token := []string{memberAdminScope}
	role := atgrp_api.OrgAtgrpRole{DisplayName: "Staff"}

	t.Run("create", func(t *testing.T) {
		write := roleWrite(t, bridgeRole, role)
		write.Action = spaces.WriteCreate
		require.ErrorIs(t, runGroupWrites(t, s, creator, token, write), ErrReservedRole)
	})

	// The host's trusted path creates it.
	putTestRole(t, repo, bridgeRole, role)
	t.Run("update", func(t *testing.T) {
		require.ErrorIs(
			t, runGroupWrites(t, s, creator, token, roleWrite(t, bridgeRole, role)),
			ErrReservedRole,
		)
	})
	t.Run("delete", func(t *testing.T) {
		require.ErrorIs(t, runGroupWrites(t, s, creator, token, spaces.Write{
			Action: spaces.WriteDelete, Collection: RoleCollection, Rkey: bridgeRole,
		}), ErrReservedRole)
	})
	t.Run("an ordinary role is unaffected", func(t *testing.T) {
		write := roleWrite(t, "helper", atgrp_api.OrgAtgrpRole{DisplayName: "Helper"})
		write.Action = spaces.WriteCreate
		require.NoError(t, runGroupWrites(t, s, creator, token, write))
		require.NoError(t, runGroupWrites(
			t, s, creator, token,
			roleWrite(t, "helper", atgrp_api.OrgAtgrpRole{DisplayName: "Helper 2"}),
		))
	})
}

func TestGroupSessionCannotChangeBridgeRoleHolders(t *testing.T) {
	s, repo := canonicalMembers(t)
	ctx := t.Context()
	token := []string{memberAdminScope}
	putTestRole(t, repo, bridgeRole, atgrp_api.OrgAtgrpRole{DisplayName: "Staff"})
	putTestRole(t, repo, "helper", atgrp_api.OrgAtgrpRole{DisplayName: "Helper"})
	admit(t, s, member, MemberRole)

	t.Run("cannot add", func(t *testing.T) {
		require.ErrorIs(t, runGroupWrites(
			t, s, creator, token, membershipWrite(t, s, member, MemberRole, bridgeRole),
		), ErrReservedRole)
	})

	admit(t, s, "did:plc:holder", MemberRole, bridgeRole)
	holder := syntax.DID("did:plc:holder")
	t.Run("cannot remove", func(t *testing.T) {
		require.ErrorIs(t, runGroupWrites(
			t, s, creator, token, membershipWrite(t, s, holder, MemberRole),
		), ErrReservedRole)
	})
	t.Run("editing other roles keeps the bridge role", func(t *testing.T) {
		require.NoError(t, runGroupWrites(
			t, s, creator, token, membershipWrite(t, s, holder, MemberRole, "helper", bridgeRole),
		))
		got, err := s.GetMembership(ctx, testGroup, holder)
		require.NoError(t, err)
		require.ElementsMatch(t, []string{MemberRole, "helper", bridgeRole}, got.Roles)
	})
	t.Run("ejecting a holder is allowed", func(t *testing.T) {
		require.NoError(t, runGroupWrites(t, s, creator, token, spaces.Write{
			Action:     spaces.WriteDelete,
			Collection: MembershipCollection,
			Rkey:       syntax.RecordKey(holder),
		}))
	})
}

func TestGroupSessionCannotDelegateBridgeRole(t *testing.T) {
	s, _ := canonicalMembers(t)
	write := roleWrite(t, "helper", atgrp_api.OrgAtgrpRole{
		DisplayName: "Helper", CanAssign: []string{bridgeRole},
	})
	write.Action = spaces.WriteCreate
	require.ErrorIs(
		t, runGroupWrites(t, s, creator, []string{memberAdminScope}, write), ErrReservedRole,
	)
}

func TestGroupSessionCannotGrantBridgeRoleInSpacePolicy(t *testing.T) {
	s, _ := canonicalMembers(t)
	ctx := t.Context()
	token := held([]string{"space:*?collection=*&manage=create&manage=update&manage=delete"})
	grants := func(extra ...spaces.AtgrpGrant) spaces.Policy {
		return spaces.Policy{
			Type: spaces.PolicyAtgrp,
			Grants: append(
				[]spaces.AtgrpGrant{{Role: AdminRole, Read: true, Write: true}}, extra...,
			),
		}
	}
	staffRead := spaces.AtgrpGrant{Role: bridgeRole, Read: true}

	_, err := s.CreateSpaceAs(
		ctx,
		testGroup,
		creator,
		token,
		docsType,
		"withbridge",
		grants(staffRead),
	)
	require.ErrorIs(t, err, ErrReservedRole)

	uri, err := s.CreateSpaceAs(ctx, testGroup, creator, token, docsType, "plain", grants())
	require.NoError(t, err)
	require.ErrorIs(
		t, s.UpdateSpacePolicyAs(ctx, uri, creator, token, grants(staffRead)), ErrReservedRole,
	)

	// The trusted path may, and an unchanged grant then survives other edits.
	require.NoError(t, s.SetSpacePolicy(ctx, uri, grants(staffRead)))
	edited := grants(staffRead)
	edited.PublicRead = true
	require.NoError(t, s.UpdateSpacePolicyAs(ctx, uri, creator, token, edited))
	changed := grants(spaces.AtgrpGrant{Role: bridgeRole, Read: true, Write: true})
	require.ErrorIs(
		t, s.UpdateSpacePolicyAs(ctx, uri, creator, token, changed), ErrReservedRole,
	)
}

func TestInviteRecordsCannotNameBridgeRoles(t *testing.T) {
	s, _ := canonicalMembers(t)
	ctx := t.Context()
	inbox := InboxSpace(member)
	write := func(value map[string]any) spaces.Write {
		return spaces.Write{
			Action: spaces.WriteCreate, Collection: InviteCollection, Rkey: "3jzfcijpj2z2a",
			Value: spaces_testutil.MustMarshalRecord(t, value),
		}
	}
	base := map[string]any{"$type": InviteCollection, "createdAt": "2026-01-01T00:00:00Z"}
	named := map[string]any{
		"$type": InviteCollection, "createdAt": "2026-01-01T00:00:00Z",
		"roles": []any{MemberRole, bridgeRole},
	}
	err := s.AuthorizeSessionWrites(
		ctx,
		inbox,
		testGroup,
		creator,
		held(nil),
		[]spaces.Write{write(named)},
	)
	require.ErrorIs(t, err, ErrReservedRole)
	// An ordinary invite gets past this rule, to the scope check.
	err = s.AuthorizeSessionWrites(
		ctx,
		inbox,
		testGroup,
		creator,
		held(nil),
		[]spaces.Write{write(base)},
	)
	require.NotErrorIs(t, err, ErrReservedRole)
}

func TestJoinNeverAssignsBridgeRoles(t *testing.T) {
	store, repo, group := newGroup(t, JoinPolicyInvite)
	ctx := t.Context()
	// Even a trusted write that marks a bridge role default is not inherited.
	_, _, err := repo.PutRecord(
		ctx, MembersSpace(group), group, RoleCollection, bridgeRole,
		spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpRole{
			DisplayName: "Staff", Default: true,
		}),
	)
	require.NoError(t, err)
	defaults, err := store.DefaultRoles(ctx, group)
	require.NoError(t, err)
	require.Equal(t, []string{MemberRole}, defaults)

	// An invite carrying roles is ignored: admission uses the defaults only.
	inbox := InboxSpace(joiner)
	_, err = repo.CreateSpace(ctx, joiner, InboxSpaceType, "self", spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublicWrite: true,
	})
	require.NoError(t, err)
	uri, _, err := repo.PutRecord(ctx, inbox, group, InviteCollection, "3jzfcijpj2z2a",
		spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": InviteCollection, "createdAt": time.Now().UTC().Format(time.RFC3339),
			"roles": []any{bridgeRole},
		}))
	require.NoError(t, err)
	_, err = store.Join(ctx, group, joiner, uri.AtSpace().String())
	require.NoError(t, err)
	membership, err := store.GetMembership(ctx, group, joiner)
	require.NoError(t, err)
	require.Equal(t, []string{MemberRole}, membership.Roles)
}
