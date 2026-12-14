package bridge_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// orphan gives did read on space the way a crash between the ledger and
// memberspace can leave it: a member list entry and its tuple, with no grant
// in the ledger.
func orphan(t *testing.T, h *harness, space habitat_syntax.SpaceURI, did syntax.DID) {
	t.Helper()
	require.NoError(t, h.env.MemberManager.AddMember(t.Context(), space, did))
}

// tupleReaders is who OpenFGA says reads space, the authority aside.
func tupleReaders(t *testing.T, h *harness, space habitat_syntax.SpaceURI) []syntax.DID {
	t.Helper()
	users, err := h.env.Perms.ListUserSubjects(t.Context(), space, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	var out []syntax.DID
	for _, did := range users {
		if did != space.SpaceAuthority() {
			out = append(out, did)
		}
	}
	return out
}

func TestWatchdogRemovesOrphanedTuples(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	require.NoError(t, k.Members(space).Put(ctx, []bridge.Member{resolve(t, k, env.Ana)}))
	orphan(t, h, space, env.Bo.DID)
	// A bare tuple, with no member list entry either.
	_, err := env.Perms.SetUserRelation(ctx, env.Cy.DID, space, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	require.ElementsMatch(t,
		[]syntax.DID{env.Ana.DID, env.Bo.DID, env.Cy.DID}, tupleReaders(t, h, space))

	require.NoError(t, h.run(bridge.WatchdogArgs{}))
	require.Equal(t, []syntax.DID{env.Ana.DID}, tupleReaders(t, h, space),
		"only the grant the ledger knows stays")
	listed, err := k.Members(space).List(ctx)
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{env.Ana.DID}, listed)
	require.True(t, env.CanRead(env.Ana.DID, space))
	require.True(t, env.CanRead(env.Group, space), "the authority is never touched")
	require.Len(t, grantRows(t, env), 1)
}

// An ordinary space of the group, and an atgrp-policy bridged space, are
// not the reconciler's business.
func TestWatchdogLeavesOtherSpacesAlone(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	plain, err := env.Spaces.CreateSpace(ctx, env.Group, "com.example.room", "plain",
		memberPolicy())
	require.NoError(t, err)
	orphan(t, h, plain, env.Bo.DID)

	require.NoError(t, h.run(bridge.WatchdogArgs{}))
	require.Equal(t, []syntax.DID{env.Bo.DID}, tupleReaders(t, h, plain))
}

// Each tick reconciles a bounded batch, and later ticks pick up where it
// stopped, wrapping round once every space was seen.
func TestWatchdogReconcilesInBoundedBatches(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithReconcileBatch(2, 3))
	env := h.env
	k := env.Kit()
	var spaces []habitat_syntax.SpaceURI
	for _, key := range []string{"a", "b", "c"} {
		space := createSpace(t, k, key, memberPolicy())
		orphan(t, h, space, env.Bo.DID)
		orphan(t, h, space, env.Cy.DID)
		spaces = append(spaces, space)
	}
	orphans := func() int {
		n := 0
		for _, space := range spaces {
			n += len(tupleReaders(t, h, space))
		}
		return n
	}
	require.Equal(t, 6, orphans())

	require.NoError(t, h.run(bridge.WatchdogArgs{}))
	require.Equal(t, 3, orphans(), "at most three removals a tick")
	require.NoError(t, h.run(bridge.WatchdogArgs{}))
	require.Equal(t, 0, orphans())

	// Wrapped round: an orphan in the first space is found again.
	orphan(t, h, spaces[0], env.Bo.DID)
	for range 3 {
		require.NoError(t, h.run(bridge.WatchdogArgs{}))
	}
	require.Equal(t, 0, orphans())
}
