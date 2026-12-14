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

func (f *fakeMemberships) MembersAmong(
	_ context.Context, group syntax.DID, dids []syntax.DID,
) (map[syntax.DID]bool, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := map[syntax.DID]bool{}
	for _, did := range dids {
		if f.members[group][did] {
			out[did] = true
		}
	}
	return out, nil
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

// BlockedAmong answers exactly as Blocked does for each user, in every state
// the gate distinguishes.
func TestGateBlockedAmongMatchesBlocked(t *testing.T) {
	users := []syntax.DID{alice, bob, "did:plc:carol"}
	for name, setup := range map[string]func(f gateFixture) habitat_syntax.SpaceURI{
		"active": func(f gateFixture) habitat_syntax.SpaceURI { return f.space },
		"suspended connection": func(f gateFixture) habitat_syntax.SpaceURI {
			require.NoError(t, f.store.SetSuspended(t.Context(), f.conn.ID, true, "why"))
			return f.space
		},
		"suspended space": func(f gateFixture) habitat_syntax.SpaceURI {
			require.NoError(t, f.db.Model(&bridge.Space{}).
				Where("connection = ?", f.conn.ID).Update("suspended", true).Error)
			return f.space
		},
		"creating": func(f gateFixture) habitat_syntax.SpaceURI {
			require.NoError(t, f.db.Model(&bridge.Space{}).
				Where("connection = ?", f.conn.ID).
				Update("state", bridge.SpaceStateCreating).Error)
			return f.space
		},
		"unknown bridged space": func(gateFixture) habitat_syntax.SpaceURI {
			return spaceURI("nope")
		},
		"other type": func(gateFixture) habitat_syntax.SpaceURI {
			return habitat_syntax.ConstructSpaceURI(groupA, "com.example.space", "self")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGateFixture(t)
			f.members.set(groupA, alice, true)
			f.members.set(groupA, bob, false)
			f.members.set(groupB, "did:plc:carol", true)
			space := setup(f)
			got, err := f.gate.BlockedAmong(t.Context(), space, users)
			require.NoError(t, err)
			for _, did := range users {
				want, err := f.gate.Blocked(t.Context(), space, spacepolicy.UserActor{DID: did})
				require.NoError(t, err)
				require.Equal(t, want, got[did], "%s", did)
			}
		})
	}
}

func TestGateBlockedAmongMembershipErrorFailsClosed(t *testing.T) {
	f := newGateFixture(t)
	f.members.err = errors.New("boom")
	_, err := f.gate.BlockedAmong(t.Context(), f.space, []syntax.DID{alice})
	require.Error(t, err)
}
