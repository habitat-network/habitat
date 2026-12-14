package authn_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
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
