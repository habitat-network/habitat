package bridge_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// gatePaths is a bridged space and an ordinary space of the group, both
// readable by Ana through their member lists, and the role check pear's
// relationship methods use.
type gatePaths struct {
	env     *bridgetest.Env
	access  *authn.Access
	bridged habitat_syntax.SpaceURI
	plain   habitat_syntax.SpaceURI
}

func newGatePaths(t *testing.T) gatePaths {
	t.Helper()
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	bridged := createSpace(t, k, "general", memberPolicy())
	require.NoError(t, k.Members(bridged).Put(t.Context(), []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo),
	}))
	plain, err := env.Spaces.CreateSpace(t.Context(), env.Group, "com.example.room", "plain",
		spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	for _, did := range []syntax.DID{env.Ana.DID, env.Bo.DID} {
		require.NoError(t, env.MemberManager.AddMember(t.Context(), plain, did))
	}
	return gatePaths{
		env:     env,
		access:  authn.NewAccess(env.Enforcer, env.Perms, env.Groups),
		bridged: bridged,
		plain:   plain,
	}
}

// holds reports whether caller holds the reader role on space, as pear's
// relationship methods ask it.
func (p gatePaths) holds(t *testing.T, caller authn.Caller, space habitat_syntax.SpaceURI) bool {
	t.Helper()
	err := caller.HoldRole(t.Context(), space, habitat_syntax.SpaceRoleReader)
	if err != nil {
		require.ErrorIs(t, err, authn.ErrDenied)
	}
	return err == nil
}

// tuple is what OpenFGA alone answers for did on space.
func (p gatePaths) tuple(t *testing.T, did syntax.DID, space habitat_syntax.SpaceURI) bool {
	t.Helper()
	ok, err := p.env.Perms.CheckUserHasSpaceRole(
		t.Context(), did, space, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	return ok
}

// A role check on a bridged space follows the gate: someone who left is
// refused while their tuple is still there, and stays refused after
// rejoining. An ordinary space answers from its tuples as before.
func TestHoldRoleFollowsTheGateOnLeaveAndRejoin(t *testing.T) {
	p := newGatePaths(t)
	env, ctx := p.env, t.Context()
	callers := map[string]authn.Caller{
		"account": p.access.Account(env.Ana.DID, scope.Set{}),
		"service": p.access.Service(env.Ana.DID),
	}
	for name, caller := range callers {
		require.True(t, p.holds(t, caller, p.bridged), name)
		require.True(t, p.holds(t, caller, p.plain), name)
	}

	env.RemoveMember(env.Ana.DID)
	require.True(t, p.tuple(t, env.Ana.DID, p.bridged), "the tuple outlives the leave")
	for name, caller := range callers {
		require.False(t, p.holds(t, caller, p.bridged), "%s after leaving", name)
		require.Equal(t, p.tuple(t, env.Ana.DID, p.plain), p.holds(t, caller, p.plain),
			"%s: an ordinary space answers from its tuples", name)
	}

	require.NoError(t, env.Store.RevokeMemberGrants(ctx, env.Deps, env.Group, env.Ana.DID))
	env.AddMember(env.Ana.DID)
	for name, caller := range callers {
		require.False(t, p.holds(t, caller, p.bridged), "%s after rejoining", name)
		require.Equal(t, p.tuple(t, env.Ana.DID, p.plain), p.holds(t, caller, p.plain),
			"%s: an ordinary space answers from its tuples", name)
	}
	require.True(t, p.holds(t, p.access.Account(env.Bo.DID, scope.Set{}), p.bridged),
		"Bo never left")
}

// A suspended connection's spaces are held by no caller but the group.
func TestHoldRoleRefusedWhileSuspended(t *testing.T) {
	p := newGatePaths(t)
	env, ctx := p.env, t.Context()
	require.NoError(t, env.Store.SetSuspended(ctx, env.Conn.ID, true, "paused"))
	for _, did := range []syntax.DID{env.Ana.DID, env.Bo.DID, env.Admin} {
		require.True(t, p.tuple(t, did, p.bridged) || did == env.Admin)
		require.False(t, p.holds(t, p.access.Account(did, scope.Set{}), p.bridged), "%s", did)
		require.False(t, p.holds(t, p.access.Service(did), p.bridged), "%s", did)
	}
	require.True(t, p.holds(t, p.access.Service(env.Group), p.bridged),
		"the group, the space's authority, is never gated")
	require.True(t, p.holds(t, p.access.Account(env.Ana.DID, scope.Set{}), p.plain))

	require.NoError(t, env.Store.SetSuspended(ctx, env.Conn.ID, false, ""))
	require.True(t, p.holds(t, p.access.Account(env.Ana.DID, scope.Set{}), p.bridged))
}

// queryCount counts the statements db runs while fn runs.
func queryCount(t *testing.T, db *gorm.DB, fn func()) int {
	t.Helper()
	n, counting := 0, false
	count := func(*gorm.DB) {
		if counting {
			n++
		}
	}
	name := "test:count:" + t.Name()
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, count))
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register(name, count))
	require.NoError(t, db.Callback().Raw().Before("gorm:raw").Register(name, count))
	counting = true
	fn()
	counting = false
	return n
}

// The bridge gate answers for a whole audience in a fixed number of queries,
// and Readers gives the same answer as asking about each user.
func TestGateBlockedAmongIsConstantQueries(t *testing.T) {
	env := bridgetest.NewEnv(t)
	uri := createSpace(t, env.Kit(), "general", memberPolicy())
	g := bridge.NewGate(env.Store, env.Groups)
	few := []syntax.DID{env.Ana.DID, env.Bo.DID, env.Dee.DID}
	many := append([]syntax.DID{}, few...)
	for i := range 40 {
		did := syntax.DID("did:plc:extra" + string(rune('a'+i%26)) + string(rune('a'+i/26)))
		env.AddMember(did)
		many = append(many, did)
	}
	env.RemoveMember(env.Bo.DID)

	var fewBlocked, manyBlocked map[syntax.DID]bool
	fewQueries := queryCount(t, env.DB, func() {
		var err error
		fewBlocked, err = g.BlockedAmong(t.Context(), uri, few)
		require.NoError(t, err)
	})
	manyQueries := queryCount(t, env.DB, func() {
		var err error
		manyBlocked, err = g.BlockedAmong(t.Context(), uri, many)
		require.NoError(t, err)
	})
	require.Equal(t, fewQueries, manyQueries, "queries do not grow with the audience")
	require.Equal(t, map[syntax.DID]bool{env.Bo.DID: true, env.Dee.DID: true}, fewBlocked)
	require.Equal(t, fewBlocked, manyBlocked)

	// Readers, which asks once, equals the per-user answer.
	k := env.Kit()
	env.AddMember(env.Bo.DID)
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo), resolve(t, k, env.Cy),
	}))
	env.RemoveMember(env.Cy.DID)
	audience, err := env.Enforcer.Readers(t.Context(), uri)
	require.NoError(t, err)
	listed, err := env.MemberManager.ListMembers(t.Context(), uri)
	require.NoError(t, err)
	want := []syntax.DID{}
	for _, entry := range listed {
		blocked, err := env.Enforcer.Gated(t.Context(), uri, entry.DID)
		require.NoError(t, err)
		if !blocked {
			want = append(want, entry.DID)
		}
	}
	want = append(want, env.Group)
	require.ElementsMatch(t, want, audience.Users)
	require.NotContains(t, audience.Users, env.Cy.DID)
}
