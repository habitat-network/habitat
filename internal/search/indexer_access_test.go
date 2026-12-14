package search

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// switchGate is a spacepolicy.Gate that closes every space while shut is set,
// as the bridge gate does for a suspended connection.
type switchGate struct{ shut atomic.Bool }

func (g *switchGate) Blocked(
	context.Context, habitat_syntax.SpaceURI, spacepolicy.Actor,
) (bool, error) {
	return g.shut.Load(), nil
}

func (g *switchGate) Closed(context.Context, habitat_syntax.SpaceURI) (bool, error) {
	return g.shut.Load(), nil
}

func (g *switchGate) PublicReaders(
	context.Context, habitat_syntax.SpaceURI,
) ([]string, bool, error) {
	return nil, false, nil
}

func (g *switchGate) BlockedAmong(
	_ context.Context, _ habitat_syntax.SpaceURI, users []syntax.DID,
) (map[syntax.DID]bool, error) {
	out := map[syntax.DID]bool{}
	for _, did := range users {
		out[did] = g.shut.Load()
	}
	return out, nil
}

// Who may read a space can change with no write to it, as when a gate closes
// it. The index keeps the access it computed until told the readers changed.
func TestIndexerRefreshesAccessWhenToldReadersChanged(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	gate := &switchGate{}
	it.access = NewAccessSource(it.perms, testEnforcer(t, it.store, it.db, it.perms).WithGate(gate))
	space, err := it.store.CreateSpace(
		ctx, testOrg, testType, "doc", spaces.Policy{Type: spaces.PolicyRelationSpace})
	require.NoError(t, err)
	_, err = it.perms.SetUserRelation(ctx, "did:plc:bob", space, habitat_syntax.SpaceRoleReader)
	require.NoError(t, err)
	put(t, it.store, space, "k1", "plans")
	it.drain(ctx)
	doc := recordURI(space, "k1")
	open := []syntax.DID{testOrg, "did:plc:bob"}
	require.ElementsMatch(t, open, it.idx.access(t, doc).Users)

	gate.shut.Store(true)
	it.drain(ctx)
	require.ElementsMatch(t, open, it.idx.access(t, doc).Users,
		"nothing was written, so nothing is recomputed by itself")

	it.x.NotifyReadersChanged(ctx, space)
	it.drain(ctx)
	require.Equal(t, []syntax.DID{testOrg}, it.idx.access(t, doc).Users)

	gate.shut.Store(false)
	it.x.NotifyReadersChanged(ctx, space)
	it.drain(ctx)
	require.ElementsMatch(t, open, it.idx.access(t, doc).Users)
}
