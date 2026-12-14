package bridge

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Memberships answers whether did is a current member of group.
// atgrp.Store.IsMember implements it.
type Memberships interface {
	IsMember(ctx context.Context, group, did syntax.DID) (bool, error)
}

type gate struct {
	store   *Store
	members Memberships
}

// NewGate returns the [spacepolicy.Gate] for bridged spaces: a kill switch for
// suspended spaces and connections and for spaces that are not active, and a members-only rule that applies
// whatever a space's policy grants. Spaces of other types are never gated.
func NewGate(store *Store, members Memberships) spacepolicy.Gate {
	return &gate{store: store, members: members}
}

// Blocked implements [spacepolicy.Gate].
func (g *gate) Blocked(
	ctx context.Context, space habitat_syntax.SpaceURI, actor spacepolicy.Actor,
) (bool, error) {
	if !habitat_syntax.IsBridgeSpaceType(space.SpaceType()) {
		return false, nil
	}
	sp, conn, err := g.store.SpaceBySpaceURI(ctx, space)
	if errors.Is(err, ErrNotBridged) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if shut(sp, conn) {
		return true, nil
	}
	did, ok := actor.Account()
	if !ok {
		return true, nil
	}
	member, err := g.members.IsMember(ctx, conn.Group, did)
	if err != nil {
		return false, fmt.Errorf("check group membership: %w", err)
	}
	return !member, nil
}

// Closed implements [spacepolicy.Gate].
func (g *gate) Closed(ctx context.Context, space habitat_syntax.SpaceURI) (bool, error) {
	if !habitat_syntax.IsBridgeSpaceType(space.SpaceType()) {
		return false, nil
	}
	sp, conn, err := g.store.SpaceBySpaceURI(ctx, space)
	if errors.Is(err, ErrNotBridged) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return shut(sp, conn), nil
}

// shut reports whether the kill switch is on for sp: the space or its
// connection is suspended, or the space is not active (still being created,
// or being deleted).
func shut(sp Space, conn Connection) bool {
	return sp.Suspended || conn.Suspended || sp.State != SpaceStateActive
}
