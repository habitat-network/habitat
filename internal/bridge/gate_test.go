package bridge_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// fakeMemberships is an in-memory Memberships keyed by group and member.
type fakeMemberships struct {
	members map[syntax.DID]map[syntax.DID]bool
	err     error
}

func (f *fakeMemberships) set(group, did syntax.DID, member bool) {
	if f.members == nil {
		f.members = map[syntax.DID]map[syntax.DID]bool{}
	}
	if f.members[group] == nil {
		f.members[group] = map[syntax.DID]bool{}
	}
	f.members[group][did] = member
}

func (f *fakeMemberships) IsMember(_ context.Context, group, did syntax.DID) (bool, error) {
	return f.members[group][did], f.err
}

// gateFixture is a connection of groupA with one bridged space.
type gateFixture struct {
	gate    spacepolicy.Gate
	members *fakeMemberships
	db      *gorm.DB
	store   *bridge.Store
	conn    bridge.Connection
	space   habitat_syntax.SpaceURI
}

func newGateFixture(t *testing.T) gateFixture {
	t.Helper()
	s, db := newStore(t)
	c := newConnection(t, s, groupA)
	uri := spaceURI("s1")
	require.NoError(t, db.Create(&bridge.Space{
		Connection: c.ID, Key: "s1", Space: uri,
		PolicyKind: "members", State: bridge.SpaceStateActive,
	}).Error)
	m := &fakeMemberships{}
	return gateFixture{
		gate: bridge.NewGate(s, m), members: m, db: db, store: s, conn: c, space: uri,
	}
}

func blocked(t *testing.T, f gateFixture, actor spacepolicy.Actor) bool {
	t.Helper()
	b, err := f.gate.Blocked(t.Context(), f.space, actor)
	require.NoError(t, err)
	return b
}

func TestGateIgnoresOtherTypes(t *testing.T) {
	// A nil store would panic on any database access.
	g := bridge.NewGate(nil, &fakeMemberships{err: errors.New("must not be called")})
	other := habitat_syntax.ConstructSpaceURI(groupA, "com.example.space", "self")
	b, err := g.Blocked(t.Context(), other, spacepolicy.UserActor{DID: alice})
	require.NoError(t, err)
	require.False(t, b)
	c, err := g.Closed(t.Context(), other)
	require.NoError(t, err)
	require.False(t, c)
}

func TestGateBlocksSuspendedSpace(t *testing.T) {
	f := newGateFixture(t)
	f.members.set(groupA, alice, true)
	require.False(t, blocked(t, f, spacepolicy.UserActor{DID: alice}))
	require.NoError(t, f.db.Model(&bridge.Space{}).
		Where("connection = ?", f.conn.ID).Update("suspended", true).Error)
	require.True(t, blocked(t, f, spacepolicy.UserActor{DID: alice}))
	closed, err := f.gate.Closed(t.Context(), f.space)
	require.NoError(t, err)
	require.True(t, closed)
}

func TestGateBlocksSuspendedConnection(t *testing.T) {
	f := newGateFixture(t)
	f.members.set(groupA, alice, true)
	require.NoError(t, f.store.SetSuspended(t.Context(), f.conn.ID, true, "why"))
	require.True(t, blocked(t, f, spacepolicy.UserActor{DID: alice}))
	closed, err := f.gate.Closed(t.Context(), f.space)
	require.NoError(t, err)
	require.True(t, closed)

	require.NoError(t, f.store.SetSuspended(t.Context(), f.conn.ID, false, ""))
	require.False(t, blocked(t, f, spacepolicy.UserActor{DID: alice}))
}

func TestGateBlocksNonMember(t *testing.T) {
	f := newGateFixture(t)
	f.members.set(groupA, bob, false)
	require.True(t, blocked(t, f, spacepolicy.UserActor{DID: bob}))
	require.True(t, blocked(t, f, spacepolicy.AnonymousActor{}))
}

func TestGateBlocksMemberOfAnotherGroup(t *testing.T) {
	f := newGateFixture(t)
	f.members.set(groupB, alice, true)
	require.True(t, blocked(t, f, spacepolicy.UserActor{DID: alice}))
}

func TestGateBlocksUnknownBridgeSpace(t *testing.T) {
	f := newGateFixture(t)
	f.members.set(groupA, alice, true)
	unknown := spaceURI("nope")
	b, err := f.gate.Blocked(t.Context(), unknown, spacepolicy.UserActor{DID: alice})
	require.NoError(t, err)
	require.True(t, b)
	c, err := f.gate.Closed(t.Context(), unknown)
	require.NoError(t, err)
	require.True(t, c)
}

func TestGateAllowsMemberOfActiveSpace(t *testing.T) {
	f := newGateFixture(t)
	f.members.set(groupA, alice, true)
	require.False(t, blocked(t, f, spacepolicy.UserActor{DID: alice}))
	closed, err := f.gate.Closed(t.Context(), f.space)
	require.NoError(t, err)
	require.False(t, closed)
}

func TestGateMembershipErrorFailsClosed(t *testing.T) {
	f := newGateFixture(t)
	f.members.err = errors.New("boom")
	_, err := f.gate.Blocked(t.Context(), f.space, spacepolicy.UserActor{DID: alice})
	require.Error(t, err)
}

func TestGateLeaveAndRejoin(t *testing.T) {
	f := newGateFixture(t)
	actor := spacepolicy.UserActor{DID: alice}
	f.members.set(groupA, alice, true)
	require.False(t, blocked(t, f, actor))
	f.members.set(groupA, alice, false)
	require.True(t, blocked(t, f, actor))
	// Rejoining lifts the block: the gate keeps no memory of the earlier
	// membership, so the host must remove the member's grants on leave.
	f.members.set(groupA, alice, true)
	require.False(t, blocked(t, f, actor))
}

func TestGateBlocksSpaceThatIsNotActive(t *testing.T) {
	for _, state := range []string{bridge.SpaceStateCreating, bridge.SpaceStateDeleting} {
		t.Run(state, func(t *testing.T) {
			f := newGateFixture(t)
			f.members.set(groupA, alice, true)
			require.NoError(t, f.db.Model(&bridge.Space{}).
				Where("connection = ?", f.conn.ID).Update("state", state).Error)
			require.True(t, blocked(t, f, spacepolicy.UserActor{DID: alice}))
			closed, err := f.gate.Closed(t.Context(), f.space)
			require.NoError(t, err)
			require.True(t, closed)
		})
	}
}
