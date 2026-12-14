package bridge

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Memberships answers who is a current member of group. atgrp.Store
// implements it.
type Memberships interface {
	IsMember(ctx context.Context, group, did syntax.DID) (bool, error)
	// MembersAmong returns the set of those of dids that are members of
	// group, in a number of queries that does not grow with len(dids).
	MembersAmong(
		ctx context.Context,
		group syntax.DID,
		dids []syntax.DID,
	) (map[syntax.DID]bool, error)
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

// BlockedAmong implements [spacepolicy.Gate]: two queries for the space and
// its connection, and the membership batch.
func (g *gate) BlockedAmong(
	ctx context.Context, space habitat_syntax.SpaceURI, users []syntax.DID,
) (map[syntax.DID]bool, error) {
	blocked := make(map[syntax.DID]bool)
	if !habitat_syntax.IsBridgeSpaceType(space.SpaceType()) || len(users) == 0 {
		return blocked, nil
	}
	all := func() map[syntax.DID]bool {
		for _, did := range users {
			blocked[did] = true
		}
		return blocked
	}
	sp, conn, err := g.store.SpaceBySpaceURI(ctx, space)
	if errors.Is(err, ErrNotBridged) {
		return all(), nil
	}
	if err != nil {
		return nil, err
	}
	if shut(sp, conn) {
		return all(), nil
	}
	members, err := g.members.MembersAmong(ctx, conn.Group, users)
	if err != nil {
		return nil, fmt.Errorf("check group membership: %w", err)
	}
	for _, did := range users {
		if !members[did] {
			blocked[did] = true
		}
	}
	return blocked, nil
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

// PublicReaders implements [spacepolicy.Gate]: on a bridged space, "anyone"
// means every member of the group, which the group's member role stands for,
// as it does in the group's own spaces. A member who has lost the member role
// is left out (narrower, never wider), and search follows membership live,
// since it matches a reader's current roles in their current groups.
func (g *gate) PublicReaders(
	_ context.Context, space habitat_syntax.SpaceURI,
) ([]string, bool, error) {
	if !habitat_syntax.IsBridgeSpaceType(space.SpaceType()) {
		return nil, false, nil
	}
	return []string{atgrp.MemberRole}, true, nil
}

// shut reports whether the kill switch is on for sp: the space or its
// connection is suspended, or the space is not active (still being created,
// or being deleted).
func shut(sp Space, conn Connection) bool {
	return sp.Suspended || conn.Suspended || sp.State != SpaceStateActive
}
