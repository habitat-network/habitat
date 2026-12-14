package bridge

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// Principal kinds.
const (
	PrincipalEmail   = "email"
	PrincipalAccount = "account"
)

// Principal is who a source ACL names: an email, or an account in a source.
type Principal struct {
	// Kind is PrincipalEmail or PrincipalAccount.
	Kind string
	// Source is the source an account belongs to; empty for an email.
	Source string
	Value  string
}

// String returns the principal as "<kind>:<value>", or
// "<kind>:<source>:<value>" when it names a source.
func (p Principal) String() string {
	if p.Source == "" {
		return p.Kind + ":" + p.Value
	}
	return p.Kind + ":" + p.Source + ":" + p.Value
}

// Resolver maps a principal to the DID of the account it names in group's
// world, if any. It says nothing about membership: the kit checks that.
type Resolver interface {
	Resolve(ctx context.Context, group syntax.DID, p Principal) (syntax.DID, bool, error)
}
