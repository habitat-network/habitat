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
}

// WithGate returns e with g set. A nil g removes the gate.
func (e *Enforcer) WithGate(g Gate) *Enforcer {
	cp := *e
	cp.gate = g
	return &cp
}
