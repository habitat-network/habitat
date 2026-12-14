package bridge_test

import (
	"context"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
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

// blockingRelations is a [bridge.Relations] that hangs on one space until its
// caller gives up, as a slow OpenFGA listing does.
type blockingRelations struct {
	bridge.Relations
	blocked habitat_syntax.SpaceURI
}

func (r blockingRelations) ListUserSubjects(
	ctx context.Context, space habitat_syntax.SpaceURI, role habitat_syntax.SpaceRole,
) ([]syntax.DID, error) {
	if space == r.blocked {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return r.Relations.ListUserSubjects(ctx, space, role)
}

// A reconciliation that hangs on one connection neither stops the stale
// check and former-member revocation of another, which run first, nor keeps
// the other's reconciliation from its turn on a later tick.
func TestWatchdogSlowReconcileDoesNotStarveOthers(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	// Ids fixed so the first tick starts with the slow connection: the
	// watchdog reconciles in id order.
	withID := func(id bridge.ConnectionID) bridge.Connection {
		conn := env.Conn
		conn.ID, conn.CreatedAt = id, time.Now()
		require.NoError(t, env.Store.CreateConnection(ctx, conn))
		return conn
	}
	slow, other := withID("aaaaaaaaaaaaaaaa"), withID("zzzzzzzzzzzzzzzz")
	slowSpace := createSpace(t, env.KitFor(slow, env.Fence), "slow", memberPolicy())
	k := env.KitFor(other, env.Fence)
	otherSpace := createSpace(t, k, "other", memberPolicy())
	require.NoError(t, k.Members(otherSpace).Put(ctx,
		[]bridge.Member{resolve(t, k, env.Ana), resolve(t, k, env.Bo)}))
	require.NoError(t, env.MemberManager.AddMember(ctx, otherSpace, env.Cy.DID))

	deps := env.Deps
	deps.Relations = blockingRelations{Relations: env.Perms, blocked: slowSpace}
	host := bridgetest.NewHost(t, env, deps, newAllStub(&stub{}),
		bridge.WithReconcileBudget(200*time.Millisecond))
	now := host.Clock.Now()
	setSynced := func(id bridge.ConnectionID, at time.Time) {
		require.NoError(t, env.DB.Model(&bridge.Connection{}).Where("id = ?", id).
			Update("access_synced_at", at).Error)
	}
	setSynced(slow.ID, now)
	setSynced(env.Conn.ID, now)
	setSynced(other.ID, now.Add(-25*time.Hour))
	env.RemoveMember(env.Ana.DID)

	tick := func() {
		t.Helper()
		runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		require.NoError(t, host.RunNow(runCtx, bridge.WatchdogArgs{}))
	}
	tick()
	require.ElementsMatch(t, []syntax.DID{env.Bo.DID, env.Cy.DID},
		tupleReaders(t, &harness{env: env}, otherSpace),
		"the first tick's budget ran out on the slow connection")
	conn, err := env.Store.GetConnection(ctx, other.ID)
	require.NoError(t, err)
	require.True(t, conn.Suspended, "the later connection is stale-checked")
	require.Equal(t, bridge.SuspendReasonStale, conn.SuspendReason)
	grants, err := env.Store.GrantsForMember(ctx, env.Group, env.Ana.DID)
	require.NoError(t, err)
	require.Empty(t, grants, "the former member is revoked")

	// The next tick starts after the slow connection, so the hanging one
	// never keeps the other's orphan in place.
	tick()
	require.Equal(t, []syntax.DID{env.Bo.DID}, tupleReaders(t, &harness{env: env}, otherSpace))
}
