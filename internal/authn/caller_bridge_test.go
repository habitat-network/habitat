package authn_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// bridgedRoom creates a bridged space under the host's group whose policy
// grants the admin role read and write, as it would an ordinary space.
func bridgedRoom(t *testing.T, h host) habitat_syntax.SpaceURI {
	t.Helper()
	uri, err := h.groups.CreateSpace(
		t.Context(), h.group, "network.habitat.bridge.fake.room", "room", spaces.Policy{
			Type:   spaces.PolicyAtgrp,
			Grants: []spaces.AtgrpGrant{{Role: atgrp.AdminRole, Read: true, Write: true}},
		},
	)
	require.NoError(t, err)
	return uri
}

func TestGroupSessionOnBridgedSpace(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	room := bridgedRoom(t, h)
	session := h.access.GroupSession(h.group, admin, fullScopes(h.group))

	// Reads are decided as for any other group space.
	require.NoError(
		t,
		h.access.GroupSession(h.group, admin, fullScopes(h.group)).ReadSpace(ctx, h.docs),
	)
	require.NoError(t, session.ReadSpace(ctx, room))
	require.NoError(t, session.DelegateRead(ctx, room))
	require.ErrorIs(
		t, h.access.GroupSession(h.group, member, fullScopes(h.group)).ReadSpace(ctx, room),
		authn.ErrDenied, "a plain member's roles do not read it",
	)

	// Only the connection writes or manages a bridged space.
	require.ErrorIs(t, session.WriteRepo(ctx, room, h.group), authn.ErrDenied)
	require.ErrorContains(
		t,
		session.WriteRepo(ctx, room, h.group),
		"bridged spaces are written only by their connection",
	)
	require.ErrorIs(t, session.RemoveFromRepo(ctx, room, h.group), authn.ErrDenied)
	for _, op := range []authn.ManageOp{
		authn.ManageCreate, authn.ManageUpdate, authn.ManageDelete, authn.ManageRemoveWriter,
		authn.ManageMembers, authn.ManageExport, authn.ManageImport,
	} {
		require.ErrorIs(t, session.ManageSpace(ctx, room, op), authn.ErrDenied, op.String())
	}

	require.NoError(t, session.ManageSpace(ctx, room, authn.ManageGetSpace), "reading the policy")

	// An ordinary space beside it is unaffected.
	require.NoError(t, session.WriteRepo(ctx, h.docs, h.group))
	require.NoError(t, session.ManageSpace(ctx, h.docs, authn.ManageDelete))
}

func TestAdminTokenDoesNotReadBridgedSpace(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	// A bridged space whose policy grants no one: the admin role record's
	// space:* permissions apply to group sessions, not to the admin's own
	// token.
	room, err := h.groups.CreateSpace(
		ctx, h.group, "network.habitat.bridge.fake.room", "closed",
		spaces.Policy{Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{}},
	)
	require.NoError(t, err)

	require.ErrorIs(
		t, h.access.Account(admin, fullScopes(admin)).ReadSpace(ctx, room), authn.ErrDenied,
	)
	require.NoError(
		t, h.access.GroupSession(h.group, admin, fullScopes(h.group)).ReadSpace(ctx, room),
		"the group session reads it like any other group space",
	)
}

// Nothing but the connection writes a bridged space's member list, tuples or
// policy, or deletes it: the bridge's watchdog counts on it when it takes an
// entry with no grant behind it for an orphan. Every caller is refused every
// management operation and every relationship role that writes, under every
// policy kind a connection gives its spaces, the group's own admin included.
func TestNoCallerManagesABridgedSpace(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	bridged := func(key habitat_syntax.SpaceKey, kind string) habitat_syntax.SpaceURI {
		uri, err := h.spaces.CreateSpace(
			ctx, h.group, "network.habitat.bridge.fake.room", key, spaces.Policy{Type: kind})
		require.NoError(t, err)
		// The authority holds every role on its spaces, as its tuples say.
		for _, role := range []habitat_syntax.SpaceRole{
			habitat_syntax.SpaceRoleOwner, habitat_syntax.SpaceRoleManager,
			habitat_syntax.SpaceRoleWriter, habitat_syntax.SpaceRoleReader,
		} {
			h.roles[fakeRole{h.group, uri, role}] = true
		}
		return uri
	}
	rooms := map[string]habitat_syntax.SpaceURI{
		"atgrp":         bridgedRoom(t, h),
		"memberspace":   bridged("members", spaces.PolicyMemberSpace),
		"relationspace": bridged("relations", spaces.PolicyRelationSpace),
	}
	callers := map[string]authn.Caller{
		"admin's account":       h.access.Account(admin, fullScopes(admin)),
		"member's account":      h.access.Account(member, fullScopes(member)),
		"group's account":       h.access.Account(h.group, fullScopes(h.group)),
		"admin's service auth":  h.access.Service(admin),
		"group's service auth":  h.access.Service(h.group),
		"admin's group session": h.access.GroupSession(h.group, admin, fullScopes(h.group)),
	}
	for kind, room := range rooms {
		for name, caller := range callers {
			for _, op := range []authn.ManageOp{
				authn.ManageUpdate, authn.ManageDelete, authn.ManageRemoveWriter,
				authn.ManageMembers, authn.ManageImport,
			} {
				require.ErrorIs(t, caller.ManageSpace(ctx, room, op), authn.ErrDenied,
					"%s: %s on a bridged %s", name, op, kind)
			}
			for _, role := range []habitat_syntax.SpaceRole{
				habitat_syntax.SpaceRoleOwner, habitat_syntax.SpaceRoleManager,
				habitat_syntax.SpaceRoleWriter,
			} {
				require.ErrorIs(t, caller.HoldRole(ctx, room, role), authn.ErrDenied,
					"%s: %s of a bridged %s", name, role, kind)
			}
		}
	}

	// An ordinary relationspace of the group's is still the group session's
	// to manage.
	plain, err := h.spaces.CreateSpace(
		ctx, h.group, "com.example.space", "plain",
		spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	h.roles[fakeRole{h.group, plain, habitat_syntax.SpaceRoleManager}] = true
	require.NoError(t, callers["admin's group session"].HoldRole(
		ctx, plain, habitat_syntax.SpaceRoleManager))
}

func TestGroupSessionCannotWriteIdentitySpace(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	identity, err := h.groups.EnsureIdentitySpace(ctx, h.group)
	require.NoError(t, err)
	session := h.access.GroupSession(h.group, admin, fullScopes(h.group))

	require.ErrorIs(t, session.WriteRepo(ctx, identity, h.group), authn.ErrDenied)
	require.ErrorContains(
		t, session.WriteRepo(ctx, identity, h.group), "identity links are written only by the host",
	)
	require.ErrorIs(t, session.RemoveFromRepo(ctx, identity, h.group), authn.ErrDenied)
	for _, op := range []authn.ManageOp{
		authn.ManageCreate, authn.ManageUpdate, authn.ManageDelete, authn.ManageRemoveWriter,
		authn.ManageMembers, authn.ManageExport, authn.ManageImport,
	} {
		require.ErrorIs(t, session.ManageSpace(ctx, identity, op), authn.ErrDenied, op.String())
	}
	require.NoError(
		t, session.ManageSpace(ctx, identity, authn.ManageGetSpace), "reading the policy",
	)
}

func TestIdentitySpaceRelationRolesAreHostOnly(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	identity, err := h.groups.EnsureIdentitySpace(ctx, h.group)
	require.NoError(t, err)
	for _, role := range []habitat_syntax.SpaceRole{
		habitat_syntax.SpaceRoleOwner, habitat_syntax.SpaceRoleManager,
		habitat_syntax.SpaceRoleWriter,
	} {
		h.roles[fakeRole{h.group, identity, role}] = true
		require.ErrorIs(t, h.access.Service(h.group).HoldRole(ctx, identity, role),
			authn.ErrDenied, string(role))
	}
	h.roles[fakeRole{h.group, identity, habitat_syntax.SpaceRoleReader}] = true
	require.NoError(
		t, h.access.Service(h.group).HoldRole(ctx, identity, habitat_syntax.SpaceRoleReader),
	)
}

// The identity space is read only by the host: an admin's group session, the
// admin's own account and a plain member are all refused, by every read path,
// while the same session still reads a bridged space its roles grant.
func TestIdentitySpaceIsNotReadByCallers(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	identity, err := h.groups.EnsureIdentitySpace(ctx, h.group)
	require.NoError(t, err)
	room := bridgedRoom(t, h)
	session := h.access.GroupSession(h.group, admin, fullScopes(h.group))

	require.ErrorIs(t, session.ReadSpace(ctx, identity), authn.ErrDenied)
	require.ErrorIs(t, session.DelegateRead(ctx, identity), authn.ErrDenied)
	grant, err := session.Reads(ctx)
	require.NoError(t, err)
	got, err := grant.Limit.ReadAccess(ctx, identity)
	require.NoError(t, err)
	require.Equal(t, scope.ReadNone, got)

	require.NoError(t, session.ReadSpace(ctx, room), "a bridged space is still read")
	got, err = grant.Limit.ReadAccess(ctx, room)
	require.NoError(t, err)
	require.Equal(t, scope.ReadAll, got)

	for _, did := range []syntax.DID{admin, member} {
		require.ErrorIs(t, h.access.Account(did, fullScopes(did)).ReadSpace(ctx, identity),
			authn.ErrDenied, did)
	}
}
