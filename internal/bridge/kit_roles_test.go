package bridge_test

import (
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spaces"
)

// atgrpPolicyFor grants role read.
func atgrpPolicyFor(role string) spaces.Policy {
	return spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: role, Read: true}},
	}
}

func TestRoleIDFormat(t *testing.T) {
	id := bridge.NewConnectionID()
	got := bridge.RoleID(id, "members")
	require.Equal(t, "bridge-"+string(id)+"-members", got)
	require.True(t, atgrp.ValidRoleID(got))
}

func TestRolesEnsure(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()

	id, err := k.Roles().Ensure(ctx, "team-a")
	require.NoError(t, err)
	require.Equal(t, bridge.RoleID(env.Conn.ID, "team-a"), id)
	again, err := k.Roles().Ensure(ctx, "team-a")
	require.NoError(t, err)
	require.Equal(t, id, again)

	var rows []bridge.Role
	require.NoError(t, env.DB.Find(&rows).Error)
	require.Equal(t, []bridge.Role{{Connection: env.Conn.ID, RoleID: id}}, rows)

	// The role has no permissions and is not a default.
	roles, err := env.Groups.DefaultRoles(ctx, env.Group)
	require.NoError(t, err)
	require.NotContains(t, roles, id)

	for _, bad := range []string{"", "Team", "a_b", "has space", "1", string(make([]byte, 65))} {
		_, err := k.Roles().Ensure(ctx, bad)
		require.Error(t, err, "name %q", bad)
	}
}

func TestRolesAssignOnlyOwnRoles(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	ana := resolve(t, k, env.Ana)

	require.ErrorIs(t, k.Roles().Assign(ctx, ana, atgrp.AdminRole), bridge.ErrNotOwned)
	require.ErrorIs(t, k.Roles().Unassign(ctx, env.Ana.DID, atgrp.AdminRole), bridge.ErrNotOwned)
	require.ErrorIs(t, k.Roles().Delete(ctx, atgrp.AdminRole), bridge.ErrNotOwned)

	// Another connection's role is not ours either.
	other := env.KitFor(env.NewConnection(), env.Fence)
	theirs, err := other.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	require.ErrorIs(t, k.Roles().Assign(ctx, ana, theirs), bridge.ErrNotOwned)
	require.ErrorIs(t, k.Roles().Delete(ctx, theirs), bridge.ErrNotOwned)

	m, err := env.Groups.GetMembership(ctx, env.Group, env.Ana.DID)
	require.NoError(t, err)
	require.NotContains(t, m.Roles, atgrp.AdminRole)
	require.Empty(t, grantRows(t, env))
}

func TestRolesAssignAndUnassign(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	id, err := k.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	ana := resolve(t, k, env.Ana)

	require.NoError(t, k.Roles().Assign(ctx, ana, id))
	require.NoError(t, k.Roles().Assign(ctx, ana, id), "idempotent")
	require.Equal(t, []bridge.Grant{
		{Connection: env.Conn.ID, Target: id, Member: env.Ana.DID, Kind: bridge.GrantKindRole},
	}, grantRows(t, env))
	m, err := env.Groups.GetMembership(ctx, env.Group, env.Ana.DID)
	require.NoError(t, err)
	require.Contains(t, m.Roles, id)

	// Unassign works by DID, for someone who left, and twice.
	env.RemoveMember(env.Ana.DID)
	require.NoError(t, k.Roles().Unassign(ctx, env.Ana.DID, id))
	require.NoError(t, k.Roles().Unassign(ctx, env.Ana.DID, id))
	require.Empty(t, grantRows(t, env))
}

func TestRolesAssignSkipsPeopleWhoLeft(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	id, err := k.Roles().Ensure(t.Context(), "team")
	require.NoError(t, err)
	ana := resolve(t, k, env.Ana)
	env.RemoveMember(env.Ana.DID)
	require.NoError(t, k.Roles().Assign(t.Context(), ana, id))
	require.Empty(t, grantRows(t, env))
}

func TestRolesDelete(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	id, err := k.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	require.NoError(t, k.Roles().Assign(ctx, resolve(t, k, env.Ana), id))
	require.NoError(t, k.Roles().Assign(ctx, resolve(t, k, env.Bo), id))

	require.NoError(t, k.Roles().Delete(ctx, id))
	for _, p := range []bridgetest.Person{env.Ana, env.Bo} {
		m, err := env.Groups.GetMembership(ctx, env.Group, p.DID)
		require.NoError(t, err)
		require.NotContains(t, m.Roles, id)
	}
	require.Empty(t, grantRows(t, env))
	var n int64
	require.NoError(t, env.DB.Model(&bridge.Role{}).Count(&n).Error)
	require.Zero(t, n)
	// Gone is gone: it is no longer ours to delete.
	require.ErrorIs(t, k.Roles().Delete(ctx, id), bridge.ErrNotOwned)
}

func TestRolesAreFenced(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	id, err := k.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	ana := resolve(t, k, env.Ana)
	// Resolving writes the group's domain link, which is not the
	// connection's to fence, so Bo is resolved before the fence closes.
	bo := resolve(t, k, env.Bo)
	require.NoError(t, k.Roles().Assign(ctx, ana, id))
	before := env.Snapshot()
	env.CloseFence()
	_, err = k.Roles().Ensure(ctx, "other")
	require.ErrorIs(t, err, bridge.ErrFenced)
	require.ErrorIs(t, k.Roles().Assign(ctx, bo, id), bridge.ErrFenced)
	require.ErrorIs(t, k.Roles().Unassign(ctx, env.Ana.DID, id), bridge.ErrFenced)
	require.ErrorIs(t, k.Roles().Delete(ctx, id), bridge.ErrFenced)
	// Resolving someone not yet linked is fenced too: no link, no mint.
	_, _, err = k.Identity().Resolve(ctx, emailOf(env.Cy))
	require.ErrorIs(t, err, bridge.ErrFenced)
	require.Equal(t, before, env.Snapshot())
}

func TestOrgSpaceViaConnectionRole(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	id, err := k.Roles().Ensure(ctx, "readers")
	require.NoError(t, err)
	uri := createSpace(t, k, "org", atgrpPolicyFor(id))
	require.False(t, env.CanRead(env.Ana.DID, uri))

	require.NoError(t, k.Roles().Assign(ctx, resolve(t, k, env.Ana), id))
	require.True(t, env.CanRead(env.Ana.DID, uri), "the holder reads")
	require.False(t, env.CanRead(env.Bo.DID, uri), "another member does not")
	require.False(t, env.CanWrite(env.Ana.DID, uri))
	require.False(t, env.CanRead(env.Dee.DID, uri), "someone outside the group does not")

	require.NoError(t, k.Roles().Unassign(ctx, env.Ana.DID, id))
	require.False(t, env.CanRead(env.Ana.DID, uri))
}

func TestRolesHolders(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	id, err := k.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	holders, err := k.Roles().Holders(ctx, id)
	require.NoError(t, err)
	require.Empty(t, holders)

	require.NoError(t, k.Roles().Assign(ctx, resolve(t, k, env.Bo), id))
	require.NoError(t, k.Roles().Assign(ctx, resolve(t, k, env.Ana), id))
	other := env.KitFor(env.NewConnection(), env.Fence)
	theirs, err := other.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	require.NoError(t, other.Roles().Assign(ctx, resolve(t, other, env.Cy), theirs))

	// A read is not fenced. Holders are listed by DID, in order.
	env.CloseFence()
	holders, err = k.Roles().Holders(ctx, id)
	require.NoError(t, err)
	want := []syntax.DID{env.Ana.DID, env.Bo.DID}
	slices.Sort(want)
	require.Equal(t, want, holders)
	env.Fence.Open()

	// Someone who left the group no longer holds the role, though the
	// ledger still has them; one who rejoined has lost it.
	env.RemoveMember(env.Bo.DID)
	holders, err = k.Roles().Holders(ctx, id)
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{env.Ana.DID}, holders)
	env.AddMember(env.Bo.DID)
	holders, err = k.Roles().Holders(ctx, id)
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{env.Ana.DID}, holders, "the rejoined member lost the role")

	require.NoError(t, k.Roles().Unassign(ctx, env.Ana.DID, id))
	holders, err = k.Roles().Holders(ctx, id)
	require.NoError(t, err)
	require.Empty(t, holders)

	// Another connection's role, or one never made, has no holders here.
	holders, err = k.Roles().Holders(ctx, theirs)
	require.NoError(t, err)
	require.Empty(t, holders)
	holders, err = k.Roles().Holders(ctx, bridge.RoleID(env.Conn.ID, "never-made"))
	require.NoError(t, err)
	require.Empty(t, holders)
}
