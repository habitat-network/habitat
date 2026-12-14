package spacepolicy

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// DenyGated means a [Gate] denied the request whatever the space's policy says.
const DenyGated DenyReason = "gated"

// Gate lets a subsystem veto reads on top of a space's own policy. The bridge
// uses it as its kill switch and to keep bridged spaces members only.
type Gate interface {
	// Blocked reports whether actor must be denied read on space whatever
	// its policy says. Never called for the space's authority.
	Blocked(ctx context.Context, space habitat_syntax.SpaceURI, actor Actor) (bool, error)
	// Closed reports whether space currently has no readers but its authority.
	Closed(ctx context.Context, space habitat_syntax.SpaceURI) (bool, error)
	// BlockedAmong returns the set of users that Blocked would block as
	// [UserActor]s, in a number of queries that does not grow with
	// len(users). Never called with the space's authority among users.
	BlockedAmong(
		ctx context.Context, space habitat_syntax.SpaceURI, users []syntax.DID,
	) (map[syntax.DID]bool, error)
	// PublicReaders says what a policy letting anyone read space means under
	// the gate. When the gate admits only some people whatever the policy
	// says, narrowed is true and roles are roles of the space's authority, an
	// org.atgrp group, whose holders stand for "anyone": [Enforcer.Readers]
	// then reports them in place of a public audience. They may name fewer
	// people than the gate admits, never more. When the gate does not narrow
	// public read on space, narrowed is false.
	PublicReaders(
		ctx context.Context, space habitat_syntax.SpaceURI,
	) (roles []string, narrowed bool, err error)
}

// WithGate returns e with g set. A nil g removes the gate.
func (e *Enforcer) WithGate(g Gate) *Enforcer {
	cp := *e
	cp.gate = g
	return &cp
}
