package bridge_test

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy"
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

// reads is every gated read path's answer for did on space: Authorize,
// Readers, the role check (account and service callers), and the gate checks
// pear's relationship methods make (Gated for one subject, Ungated for a
// list).
func (p gatePaths) reads(
	t *testing.T,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
) map[string]bool {
	t.Helper()
	ctx := t.Context()
	audience, err := p.env.Enforcer.Readers(ctx, space)
	require.NoError(t, err)
	gated, err := p.env.Enforcer.Gated(ctx, space, did)
	require.NoError(t, err)
	ungated, err := p.env.Enforcer.Ungated(ctx, space, []syntax.DID{did})
	require.NoError(t, err)
	return map[string]bool{
		"authorize":    p.env.CanRead(did, space),
		"readers":      slices.Contains(audience.Users, did),
		"role account": p.holds(t, p.access.Account(did, scope.Set{}), space),
		"role service": p.holds(t, p.access.Service(did), space),
		"gated":        !gated,
		"ungated":      len(ungated) == 1,
	}
}

func (p gatePaths) requireReads(
	t *testing.T, want bool, did syntax.DID, space habitat_syntax.SpaceURI, when string,
) {
	t.Helper()
	for path, got := range p.reads(t, did, space) {
		require.Equal(t, want, got, "%s: %s", when, path)
	}
}

// Leaving and rejoining, however quickly and with no revocation in between,
// takes a member's bridge access away on every gated path, until a connector
// grants again. An ordinary space answers from its tuples as before.
func TestLeaveAndRejoinLosesBridgeAccessOnEveryPath(t *testing.T) {
	p := newGatePaths(t)
	env, ctx := p.env, t.Context()
	k := env.Kit()
	p.requireReads(t, true, env.Ana.DID, p.bridged, "granted")
	plainBefore := p.reads(t, env.Ana.DID, p.plain)

	env.RemoveMember(env.Ana.DID)
	require.True(t, p.tuple(t, env.Ana.DID, p.bridged), "the tuple outlives the leave")
	p.requireReads(t, false, env.Ana.DID, p.bridged, "after leaving")

	env.AddMember(env.Ana.DID)
	require.True(t, p.tuple(t, env.Ana.DID, p.bridged), "nothing revoked the tuple")
	require.Len(t, grantRows(t, env), 2, "nor the ledger row")
	p.requireReads(t, false, env.Ana.DID, p.bridged, "after rejoining")
	require.Equal(t, plainBefore, p.reads(t, env.Ana.DID, p.plain),
		"an ordinary space is not gated")
	p.requireReads(t, true, env.Bo.DID, p.bridged, "Bo never left")

	// The connector's next grant restores access.
	require.NoError(t, k.Members(p.bridged).Put(ctx, []bridge.Member{resolve(t, k, env.Ana)}))
	p.requireReads(t, true, env.Ana.DID, p.bridged, "granted again")
}

// A connection role goes with the membership: leaving drops the
// membership's roles, so a rejoined member holds none of them until the
// connector assigns the role again.
func TestLeaveAndRejoinDropsConnectionRoles(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx, k := t.Context(), env.Kit()
	roleID, err := k.Roles().Ensure(ctx, "readers")
	require.NoError(t, err)
	org := createSpace(t, k, "org", atgrpPolicyFor(roleID))
	require.NoError(t, k.Roles().Assign(ctx, resolve(t, k, env.Ana), roleID))
	require.True(t, env.CanRead(env.Ana.DID, org))

	env.RemoveMember(env.Ana.DID)
	env.AddMember(env.Ana.DID)
	membership, err := env.Groups.GetMembership(ctx, env.Group, env.Ana.DID)
	require.NoError(t, err)
	require.NotContains(t, membership.Roles, roleID, "a new membership has default roles only")
	require.False(t, env.CanRead(env.Ana.DID, org))

	require.NoError(t, k.Roles().Assign(ctx, resolve(t, k, env.Ana), roleID))
	require.True(t, env.CanRead(env.Ana.DID, org))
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

// queryCounters keeps each queryCount's callbacks' names unique.
var queryCounters atomic.Int64

// queryCount counts the statements db runs while fn runs.
func queryCount(t *testing.T, db *gorm.DB, fn func()) int {
	t.Helper()
	n, counting := 0, false
	count := func(*gorm.DB) {
		if counting {
			n++
		}
	}
	name := fmt.Sprintf("test:count:%s:%d", t.Name(), queryCounters.Add(1))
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
	k := env.Kit()
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo),
	}))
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
	// Bo left and Dee is no member; Ana and the extras hold their memberships
	// (the extras have no grant, which this check leaves to the member list).
	require.Equal(t, map[syntax.DID]bool{env.Bo.DID: true, env.Dee.DID: true}, fewBlocked)
	require.Equal(t, fewBlocked, manyBlocked)
	for _, did := range many {
		blocked, err := g.Blocked(t.Context(), uri, spacepolicy.UserActor{DID: did})
		require.NoError(t, err)
		require.Equal(t, manyBlocked[did], blocked, "Blocked agrees with BlockedAmong for %s", did)
	}

	// Readers, which asks once, equals the per-user answer.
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

// A member grant from before grants recorded their membership blocks its
// member until a connector grants again.
func TestUnstampedMemberGrantBlocksUntilRegranted(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{resolve(t, k, env.Ana)}))
	require.True(t, env.CanRead(env.Ana.DID, uri))

	require.NoError(t, env.DB.Model(&bridge.Grant{}).
		Where("member = ?", env.Ana.DID).Update("membership", "").Error)
	require.False(t, env.CanRead(env.Ana.DID, uri), "an unstamped grant admits nobody")

	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{resolve(t, k, env.Ana)}))
	require.True(t, env.CanRead(env.Ana.DID, uri), "granting again stamps the row")
}
