package authn

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"

	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// Account is a person's own OAuth session.
//
// The space's policy decides what an account may do, and always admits the
// space's authority. The token's scopes are a further limit only under
// [EnforceAccountScopes] or [EnforceNarrowedAccountScopes]. A group's account is refused wherever it would act
// as a space's authority or as its own member: a group acts through a
// [GroupSession].
type Account struct {
	DID syntax.DID
	// Scopes are the operations the token grants.
	Scopes scope.Set
	// Unscoped marks a session whose token asked for no particular access: it
	// carries no scope, or only ones that say nothing of what they grant, such
	// as mcp and atproto. It matters only under
	// [EnforceNarrowedAccountScopes].
	Unscoped bool

	access *Access
}

var _ Caller = Account{}

// Subject implements [Caller].
func (c Account) Subject() (syntax.DID, bool) { return c.DID, c.DID != "" }

// AsGroupSession implements [Caller].
func (Account) AsGroupSession() (GroupSession, bool) { return GroupSession{}, false }

func (c Account) bind(access *Access) Caller {
	c.access = access
	return c
}

func (c Account) spanAttributes() []attribute.KeyValue {
	return []attribute.KeyValue{telemetry.EndUser(c.DID)}
}

// scoped denies when token scopes are enforced and allowed is false.
func (c Account) scoped(access *Access, allowed bool, what string) error {
	if allowed || access.accountScopes == accountScopesIgnored ||
		(access.accountScopes == accountScopesNarrowed && c.Unscoped) {
		return nil
	}
	return denied("the token's scopes do not cover %s", what)
}

// ReadSpace implements [Caller].
func (c Account) ReadSpace(ctx context.Context, space habitat_syntax.SpaceURI) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if err := access.notGroupAuthority(ctx, c.DID, space); err != nil {
		return err
	}
	if err := access.policy(ctx, c.DID, space, spacepolicy.ActionRead); err != nil {
		return err
	}
	return c.scoped(access, c.Scopes.ReadAccess(space) == scope.ReadAll, "reading the space")
}

// DelegateRead implements [Caller]. An account asks for itself. A group's
// account does not: its token names no member whose roles bound the read.
func (c Account) DelegateRead(ctx context.Context, space habitat_syntax.SpaceURI) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.DID == "" {
		return denied("caller identifies no account")
	}
	if err := access.notGroup(ctx, c.DID); err != nil {
		return err
	}
	return c.scoped(access, c.Scopes.ReadAccess(space) == scope.ReadAll, "reading the space")
}

// Reads implements [Caller]. An account reads the spaces it may read that
// its token's scopes cover: a stream carries no more than the client was
// granted, whether or not scopes are enforced elsewhere. A group's account
// does not read across spaces: its token names no member to bound it.
func (c Account) Reads(ctx context.Context) (ReadGrant, error) {
	access, err := c.access.ready()
	if err != nil {
		return ReadGrant{}, err
	}
	if c.DID == "" {
		return ReadGrant{}, denied("caller identifies no account")
	}
	if err := access.notGroup(ctx, c.DID); err != nil {
		return ReadGrant{}, err
	}
	return ReadGrant{Reader: c.DID, Limit: fixedLimit{c.Scopes}}, nil
}

// WriteRepo implements [Caller]. An account writes only its own repo.
func (c Account) WriteRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.DID == "" || repo != c.DID {
		return denied("an account writes only its own repo")
	}
	// A group writes only through a session one of its members authorized,
	// in its own spaces and in anyone else's.
	if err := access.notGroup(ctx, c.DID); err != nil {
		return err
	}
	if err := access.writePolicy(ctx, c.DID, space); err != nil {
		return err
	}
	return c.scoped(access, c.Scopes.WritesIn(space), "writing in the space")
}

// RemoveFromRepo implements [Caller]. An account deletes only from its own
// repo.
func (c Account) RemoveFromRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.DID == "" || repo != c.DID {
		return denied("an account deletes only from its own repo")
	}
	// A group writes only through a session one of its members authorized,
	// in its own spaces and in anyone else's.
	if err := access.notGroup(ctx, c.DID); err != nil {
		return err
	}
	return c.scoped(access, c.Scopes.WritesIn(space), "deleting from the space")
}

// ManageSpace implements [Caller]. An account creates spaces only under its
// own DID; an existing space's policy decides the rest.
func (c Account) ManageSpace(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	op ManageOp,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if op == ManageCreate {
		if c.DID == "" || space.SpaceAuthority() != c.DID {
			return denied("an account creates spaces only under its own DID")
		}
		if err := access.notGroup(ctx, c.DID); err != nil {
			return err
		}
		return c.scoped(
			access, c.Scopes.AllowsManage(space, scope.ActionCreate), "creating the space",
		)
	}
	rule, ok := op.rule()
	if !ok {
		return denied("unknown space operation")
	}
	if err := access.notGroupAuthority(ctx, c.DID, space); err != nil {
		return err
	}
	if err := access.policy(ctx, c.DID, space, rule.action); err != nil {
		return err
	}
	return c.scoped(access, rule.allowedBy(c.Scopes, space), op.String()+" on the space")
}

// HoldAccess implements [Caller]. Relations are not scoped by the token, so
// its scopes are not consulted.
func (c Account) HoldAccess(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if err := access.notGroupAuthority(ctx, c.DID, space); err != nil {
		return err
	}
	return access.holdsAccess(ctx, c.DID, space, a)
}

// GroupMember implements [Caller].
func (c Account) GroupMember(ctx context.Context, group syntax.DID) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	return access.member(ctx, group, c.DID)
}

// GroupMethod implements [Caller].
func (c Account) GroupMethod(ctx context.Context, group syntax.DID, method syntax.NSID) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if err := access.method(ctx, group, c.DID, method); err != nil {
		return err
	}
	return c.scoped(
		access,
		c.Scopes.Allows(scope.RPC{Method: scope.Selector(method), Aud: scope.Any}),
		"calling "+method.String(),
	)
}

// MintServiceAuth implements [Caller]. An account is signed for in its own
// name. A group's account is not: service auth as a group is signed only for
// a session one of its members authorized.
func (c Account) MintServiceAuth(ctx context.Context, aud string, lxm syntax.NSID) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.DID == "" {
		return denied("caller identifies no account")
	}
	if err := access.notGroup(ctx, c.DID); err != nil {
		return err
	}
	return c.scoped(access, c.Scopes.Allows(rpcTo(aud, lxm)), "calling "+rpcName(aud, lxm))
}
