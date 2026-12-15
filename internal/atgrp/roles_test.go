package atgrp

import (
	"fmt"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	atgrp_policy "github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	"github.com/habitat-network/habitat/internal/spaces"
)

const (
	testBridgeRole = "bridge-abcdefghijklmnop-members"
	testMember     = syntax.DID("did:plc:rolemember")
)

func roleStore(t *testing.T) *Store {
	t.Helper()
	s, _ := testGroupStore(t)
	require.NoError(t, s.Admit(t.Context(), testGroup, testMember))
	return s
}

func heldRoles(t *testing.T, s *Store, member syntax.DID) []string {
	t.Helper()
	m, err := s.GetMembership(t.Context(), testGroup, member)
	require.NoError(t, err)
	return m.Roles
}

func TestPutRoleAndAddMemberRole(t *testing.T) {
	s := roleStore(t)
	ctx := t.Context()
	require.NoError(t, s.PutRole(ctx, testGroup, testBridgeRole,
		atgrp_api.OrgAtgrpRole{DisplayName: "Members"}))
	require.NoError(t, s.AddMemberRole(ctx, testGroup, testMember, testBridgeRole))

	held, err := s.MemberRoles(ctx, testGroup, testMember)
	require.NoError(t, err)
	require.Contains(t, held, atgrp_policy.RoleID(testBridgeRole))
	require.Contains(t, heldRoles(t, s, testMember), MemberRole, "other roles are kept")

	// Putting the same role again writes nothing.
	space := MembersSpace(testGroup)
	before, err := s.spaces.GetRecord(ctx, space, testGroup, RoleCollection, testBridgeRole)
	require.NoError(t, err)
	require.NoError(t, s.PutRole(ctx, testGroup, testBridgeRole,
		atgrp_api.OrgAtgrpRole{DisplayName: "Members"}))
	after, err := s.spaces.GetRecord(ctx, space, testGroup, RoleCollection, testBridgeRole)
	require.NoError(t, err)
	require.Equal(t, before.Cid, after.Cid)

	// A changed role is updated in place.
	require.NoError(t, s.PutRole(ctx, testGroup, testBridgeRole,
		atgrp_api.OrgAtgrpRole{DisplayName: "Renamed"}))
	role, err := s.getRole(ctx, testGroup, testBridgeRole)
	require.NoError(t, err)
	require.Equal(t, "Renamed", role.DisplayName)
}

func TestPutRoleRefusals(t *testing.T) {
	s := roleStore(t)
	for name, tc := range map[string]struct {
		id   string
		role atgrp_api.OrgAtgrpRole
	}{
		"not a bridge role":    {"admin", atgrp_api.OrgAtgrpRole{}},
		"invalid id":           {"bridge-A_", atgrp_api.OrgAtgrpRole{}},
		"permissions":          {testBridgeRole, atgrp_api.OrgAtgrpRole{Permissions: []string{"space:*"}}},
		"can assign":           {testBridgeRole, atgrp_api.OrgAtgrpRole{CanAssign: []string{"*"}}},
		"display name too big": {testBridgeRole, atgrp_api.OrgAtgrpRole{DisplayName: string(make([]byte, 641))}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Error(t, s.PutRole(t.Context(), testGroup, tc.id, tc.role))
		})
	}
}

func TestAddMemberRoleIdempotent(t *testing.T) {
	s := roleStore(t)
	ctx := t.Context()
	require.NoError(t, s.PutRole(ctx, testGroup, testBridgeRole, atgrp_api.OrgAtgrpRole{}))
	require.NoError(t, s.AddMemberRole(ctx, testGroup, testMember, testBridgeRole))
	before, err := s.GetMembership(ctx, testGroup, testMember)
	require.NoError(t, err)
	require.NoError(t, s.AddMemberRole(ctx, testGroup, testMember, testBridgeRole))
	after, err := s.GetMembership(ctx, testGroup, testMember)
	require.NoError(t, err)
	require.Equal(t, before, after, "a held role changes nothing, not even the record's cid")
}

func TestAddMemberRoleRespectsCap(t *testing.T) {
	s := roleStore(t)
	ctx := t.Context()
	// 99 bridge roles plus the member role is 100: the cap.
	for i := range 99 {
		id := fmt.Sprintf("bridge-abcdefghijklmnop-%s", letters(i))
		require.NoError(t, s.PutRole(ctx, testGroup, id, atgrp_api.OrgAtgrpRole{}))
		require.NoError(t, s.AddMemberRole(ctx, testGroup, testMember, id))
	}
	require.Len(t, heldRoles(t, s, testMember), 100)
	require.NoError(t, s.PutRole(ctx, testGroup, testBridgeRole, atgrp_api.OrgAtgrpRole{}))
	err := s.AddMemberRole(ctx, testGroup, testMember, testBridgeRole)
	require.ErrorIs(t, err, ErrInvalidRecord)
	require.Len(t, heldRoles(t, s, testMember), 100)
}

func TestAddMemberRoleNeedsMemberAndRole(t *testing.T) {
	s := roleStore(t)
	ctx := t.Context()
	require.NoError(t, s.PutRole(ctx, testGroup, testBridgeRole, atgrp_api.OrgAtgrpRole{}))
	require.ErrorIs(t,
		s.AddMemberRole(ctx, testGroup, "did:plc:stranger", testBridgeRole),
		spaces.ErrRecordNotFound, "someone who is not a member")
	require.ErrorIs(t,
		s.AddMemberRole(ctx, testGroup, testMember, "bridge-abcdefghijklmnop-nothere"),
		spaces.ErrRecordNotFound, "a role that was never put")
}

func TestRemoveMemberRole(t *testing.T) {
	s := roleStore(t)
	ctx := t.Context()
	require.NoError(t, s.PutRole(ctx, testGroup, testBridgeRole, atgrp_api.OrgAtgrpRole{}))
	require.NoError(t, s.AddMemberRole(ctx, testGroup, testMember, testBridgeRole))
	require.NoError(t, s.RemoveMemberRole(ctx, testGroup, testMember, testBridgeRole))
	require.NotContains(t, heldRoles(t, s, testMember), testBridgeRole)
	// Not held, not a member, no such role: all no-ops.
	require.NoError(t, s.RemoveMemberRole(ctx, testGroup, testMember, testBridgeRole))
	require.NoError(t, s.RemoveMemberRole(ctx, testGroup, "did:plc:stranger", testBridgeRole))
}

func TestDeleteRoleDropsFromMemberships(t *testing.T) {
	s := roleStore(t)
	ctx := t.Context()
	other := syntax.DID("did:plc:otherrolemember")
	require.NoError(t, s.Admit(ctx, testGroup, other))
	require.NoError(t, s.PutRole(ctx, testGroup, testBridgeRole, atgrp_api.OrgAtgrpRole{}))
	require.NoError(t, s.AddMemberRole(ctx, testGroup, testMember, testBridgeRole))
	require.NoError(t, s.AddMemberRole(ctx, testGroup, other, testBridgeRole))

	require.NoError(t, s.DeleteRole(ctx, testGroup, testBridgeRole))
	require.NotContains(t, heldRoles(t, s, testMember), testBridgeRole)
	require.NotContains(t, heldRoles(t, s, other), testBridgeRole)
	_, err := s.getRole(ctx, testGroup, testBridgeRole)
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	// The members stay members, with their other roles.
	require.Contains(t, heldRoles(t, s, testMember), MemberRole)
	require.NoError(t, s.DeleteRole(ctx, testGroup, testBridgeRole), "deleting twice is fine")
	require.Error(t, s.DeleteRole(ctx, testGroup, AdminRole), "only bridge roles")
}

func letters(i int) string {
	return string(rune('a'+i/26)) + string(rune('a'+i%26))
}

func TestRoleHoldersAmong(t *testing.T) {
	s := roleStore(t)
	ctx := t.Context()
	other := syntax.DID("did:plc:otherrolemember")
	left := syntax.DID("did:plc:leftrolemember")
	require.NoError(t, s.Admit(ctx, testGroup, other))
	require.NoError(t, s.Admit(ctx, testGroup, left))
	require.NoError(t, s.PutRole(ctx, testGroup, testBridgeRole, atgrp_api.OrgAtgrpRole{}))
	require.NoError(t, s.AddMemberRole(ctx, testGroup, testMember, testBridgeRole))
	require.NoError(t, s.AddMemberRole(ctx, testGroup, left, testBridgeRole))

	// Leaving and rejoining drops the role.
	require.NoError(t, s.Leave(ctx, testGroup, left))
	require.NoError(t, s.Admit(ctx, testGroup, left))

	stranger := syntax.DID("did:plc:stranger")
	got, err := s.RoleHoldersAmong(ctx, testGroup, testBridgeRole,
		[]syntax.DID{stranger, other, left, testMember, testMember})
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{testMember}, got)

	got, err = s.RoleHoldersAmong(ctx, testGroup, testBridgeRole, nil)
	require.NoError(t, err)
	require.Empty(t, got)

	_, err = s.RoleHoldersAmong(ctx, testGroup, AdminRole, []syntax.DID{testMember})
	require.Error(t, err, "only bridge roles")
}
