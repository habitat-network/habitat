package bridge

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Memberships answers who is a current member of group. atgrp.Store
// implements it.
type Memberships interface {
	// MembershipsAmong returns, for each of dids that is a member of group,
	// its membership's stamp, which differs for every membership a person
	// holds, so leaving and rejoining changes it. It runs a number of
	// queries that does not grow with len(dids).
	MembershipsAmong(
		ctx context.Context,
		group syntax.DID,
		dids []syntax.DID,
	) (map[syntax.DID]string, error)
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

// Blocked implements [spacepolicy.Gate]. It is [gate.BlockedAmong] for one
// user, so the two always agree.
func (g *gate) Blocked(
	ctx context.Context, space habitat_syntax.SpaceURI, actor spacepolicy.Actor,
) (bool, error) {
	if !habitat_syntax.IsBridgeSpaceType(space.SpaceType()) {
		return false, nil
	}
	did, ok := actor.Account()
	if !ok {
		return true, nil // only accounts are ever admitted
	}
	blocked, err := g.BlockedAmong(ctx, space, []syntax.DID{did})
	if err != nil {
		return false, err
	}
	return blocked[did], nil
}

// BlockedAmong implements [spacepolicy.Gate], in four queries whatever the
// number of users (beyond 500 of them, one more of each batch query per 500):
// the space and its connection, the members' memberships, and, on a
// memberspace, their grants.
//
// A user is blocked when the kill switch is on, when they are not a member
// of the connection's group, and, on a memberspace, when the connection's
// member grant for them was made under a membership other than the one they
// hold now. Rejoining is a new membership, so it voids the grants of the old
// one (and with them the member-list entry and tuple they left behind) until
// a connector grants again; a grant with no stamp, made before grants were
// stamped, is void the same way. A connection role needs no such check: leaving
// drops the membership and the roles in it.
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
	memberships, err := g.members.MembershipsAmong(ctx, conn.Group, users)
	if err != nil {
		return nil, fmt.Errorf("check group membership: %w", err)
	}
	var grants map[syntax.DID]string
	if sp.PolicyKind == spaces.PolicyMemberSpace {
		members := make([]syntax.DID, 0, len(memberships))
		for did := range memberships {
			members = append(members, did)
		}
		slices.Sort(members)
		grants, err = g.store.MemberGrantStamps(ctx, conn.ID, space, members)
		if err != nil {
			return nil, err
		}
	}
	for _, did := range users {
		membership, member := memberships[did]
		switch {
		case !member:
			blocked[did] = true
		default:
			// A grant made under another membership (or before grants were
			// stamped) is void until a connector grants again. No grant at all
			// is not this check's business: then the member list gives the
			// member nothing of the connection's, and a public space's reach
			// (the group's members) is not a member grant.
			if stamp, granted := grants[did]; granted && (stamp == "" || stamp != membership) {
				blocked[did] = true
			}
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
