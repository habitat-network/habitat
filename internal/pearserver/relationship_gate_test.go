package pearserver_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const bridgeRoomType = syntax.NSID("network.habitat.bridge.fake.room")

// relationGate is a spacepolicy.Gate that blocks the accounts listed per
// space, or everyone on a shut space, as the bridge gate does for someone who
// left the group and for a suspended connection.
type relationGate struct {
	blocked map[habitat_syntax.SpaceURI]map[syntax.DID]bool
	shut    map[habitat_syntax.SpaceURI]bool
}

func (g *relationGate) Blocked(
	_ context.Context, space habitat_syntax.SpaceURI, actor spacepolicy.Actor,
) (bool, error) {
	did, ok := actor.Account()
	return g.shut[space] || !ok || g.blocked[space][did], nil
}

func (g *relationGate) Closed(_ context.Context, space habitat_syntax.SpaceURI) (bool, error) {
	return g.shut[space], nil
}

func (g *relationGate) PublicReaders(
	context.Context, habitat_syntax.SpaceURI,
) ([]string, bool, error) {
	return nil, false, nil
}

func (g *relationGate) BlockedAmong(
	_ context.Context, space habitat_syntax.SpaceURI, users []syntax.DID,
) (map[syntax.DID]bool, error) {
	out := map[syntax.DID]bool{}
	for _, did := range users {
		if g.shut[space] || g.blocked[space][did] {
			out[did] = true
		}
	}
	return out, nil
}

// gatedRelations is a server whose caller, owner, reads a bridged space and
// an ordinary one, on both of which alice and bob are readers.
type gatedRelations struct {
	ts      *pearserver_testutil.TestServer
	gate    *relationGate
	bridged habitat_syntax.SpaceURI
	plain   habitat_syntax.SpaceURI
}

func newGatedRelations(t *testing.T) gatedRelations {
	t.Helper()
	g := &relationGate{
		blocked: map[habitat_syntax.SpaceURI]map[syntax.DID]bool{},
		shut:    map[habitat_syntax.SpaceURI]bool{},
	}
	ts := pearserver_testutil.NewTestServer(t,
		pearserver_testutil.WithGate(g),
		pearserver_testutil.WithVerifier(
			authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: owner}},
		),
	)
	r := gatedRelations{
		ts: ts, gate: g,
		bridged: newSpace(t, ts, bridgeRoomType, "room"),
		plain:   newSpace(t, ts, docsTp, "doc"),
	}
	for _, space := range []habitat_syntax.SpaceURI{r.bridged, r.plain} {
		for _, did := range []syntax.DID{alice, bob} {
			_, err := ts.PermStore.SetUserRelation(
				t.Context(), did, space, habitat_syntax.SpaceRoleReader)
			require.NoError(t, err)
		}
	}
	return r
}

// leave makes the gate block did on the bridged space, as the bridge gate
// does once did has left the group, while its tuple stays.
func (r gatedRelations) leave(did syntax.DID) {
	if r.gate.blocked[r.bridged] == nil {
		r.gate.blocked[r.bridged] = map[syntax.DID]bool{}
	}
	r.gate.blocked[r.bridged][did] = true
}

func (r gatedRelations) checkUser(
	t *testing.T, subject syntax.DID, space habitat_syntax.SpaceURI,
) (int, bool) {
	t.Helper()
	var out habitat.NetworkHabitatRelationshipCheckUserRelationOutput
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		r.ts.Server.CheckUserRelation,
		url.Values{
			"subject": {subject.String()}, "space": {space.String()}, "relation": {"reader"},
		},
		&out,
	)
	return code, out.Allowed
}

func (r gatedRelations) resolveRelations(t *testing.T, space habitat_syntax.SpaceURI) []string {
	t.Helper()
	var out habitat.NetworkHabitatRelationshipResolveRelationsOutput
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		r.ts.Server.ResolveRelations,
		url.Values{"space": {space.String()}, "relation": {"reader"}},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	return out.Dids
}

func (r gatedRelations) relatedSpaces(t *testing.T, did syntax.DID) []string {
	t.Helper()
	var out habitat.NetworkHabitatRelationshipListRelatedSpacesOutput
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		r.ts.Server.ListRelatedSpaces,
		url.Values{"did": {did.String()}, "relation": {"reader"}},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	return out.Spaces
}

// Someone the gate blocks on a bridged space holds no relation there in any
// relationship method, while their tuple is still in place; ordinary spaces
// answer as before.
func TestServer_RelationshipMethodsFollowTheGate(t *testing.T) {
	r := newGatedRelations(t)
	for _, did := range []syntax.DID{alice, bob} {
		for _, space := range []habitat_syntax.SpaceURI{r.bridged, r.plain} {
			code, allowed := r.checkUser(t, did, space)
			require.Equal(t, http.StatusOK, code)
			require.True(t, allowed)
		}
	}

	r.leave(alice)
	code, allowed := r.checkUser(t, alice, r.bridged)
	require.Equal(t, http.StatusOK, code)
	require.False(t, allowed, "a member who left holds no relation on the bridged space")
	_, allowed = r.checkUser(t, bob, r.bridged)
	require.True(t, allowed, "bob never left")
	_, allowed = r.checkUser(t, alice, r.plain)
	require.True(t, allowed, "an ordinary space is not gated")

	require.NotContains(t, r.resolveRelations(t, r.bridged), alice.String())
	require.Contains(t, r.resolveRelations(t, r.bridged), bob.String())
	require.Contains(t, r.resolveRelations(t, r.plain), alice.String())

	related := r.relatedSpaces(t, alice)
	require.NotContains(t, related, r.bridged.AtSpace().String())
	require.Contains(t, related, r.plain.AtSpace().String())
	require.Contains(t, r.relatedSpaces(t, bob), r.bridged.AtSpace().String())
}

// While a connection is suspended nobody but the group reads its spaces, so
// no caller or subject holds a relation there.
func TestServer_RelationshipMethodsWhileSuspended(t *testing.T) {
	r := newGatedRelations(t)
	r.gate.shut[r.bridged] = true

	code, _ := r.checkUser(t, bob, r.bridged)
	require.Equal(t, http.StatusBadRequest, code,
		"the caller holds no role either, and is told the space is not there")
	code, allowed := r.checkUser(t, bob, r.plain)
	require.Equal(t, http.StatusOK, code)
	require.True(t, allowed)
	for _, did := range []syntax.DID{alice, bob} {
		require.NotContains(t, r.relatedSpaces(t, did), r.bridged.AtSpace().String())
		require.Contains(t, r.relatedSpaces(t, did), r.plain.AtSpace().String())
	}
}
