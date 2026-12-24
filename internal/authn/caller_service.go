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

// Service is atproto service auth: a request DID signed, usually through its
// PDS proxying the account's call. It carries no scopes.
//
// A service caller is trusted as its DID's account for what service auth is
// accepted for today: reading and writing spaces as the space's policy
// allows, relationship roles, and group membership and methods. It never
// manages a space, which only OAuth sessions do, and a group's DID is
// refused wherever it would act as a space's authority or as its own
// member: service auth names no member who authorized it.
type Service struct {
	DID syntax.DID

	access *Access
}

var _ Caller = Service{}

// Subject implements [Caller].
func (c Service) Subject() (syntax.DID, bool) { return c.DID, c.DID != "" }

// AsGroupSession implements [Caller].
func (Service) AsGroupSession() (GroupSession, bool) { return GroupSession{}, false }

// AsGroupActor implements [Caller].
func (Service) AsGroupActor() (GroupActor, bool) { return GroupActor{}, false }

func (c Service) bind(access *Access) Caller {
	c.access = access
	return c
}

func (c Service) spanAttributes() []attribute.KeyValue {
	return []attribute.KeyValue{telemetry.EndUser(c.DID)}
}

// ReadSpace implements [Caller].
func (c Service) ReadSpace(ctx context.Context, space habitat_syntax.SpaceURI) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if err := access.notGroupAuthority(ctx, c.DID, space); err != nil {
		return err
	}
	return access.policy(ctx, c.DID, space, spacepolicy.ActionRead)
}

// DelegateRead implements [Caller]. Delegation tokens are signed only for
// OAuth sessions.
func (c Service) DelegateRead(context.Context, habitat_syntax.SpaceURI) error {
	if _, err := c.access.ready(); err != nil {
		return err
	}
	return denied("service auth is not issued delegation tokens")
}

// Reads implements [Caller]. A service reads the spaces its DID may read. It
// carries no scopes to narrow them.
func (c Service) Reads(ctx context.Context) (ReadGrant, error) {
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
	return ReadGrant{Reader: c.DID, Limit: fixedLimit{scope.Unrestricted{}}}, nil
}

// WriteRepo implements [Caller]. A service writes only its own DID's repo.
func (c Service) WriteRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.DID == "" || repo != c.DID {
		return denied("a service writes only its own repo")
	}
	// A group writes only through a session one of its members authorized,
	// in its own spaces and in anyone else's.
	if err := access.notGroup(ctx, c.DID); err != nil {
		return err
	}
	return access.writePolicy(ctx, c.DID, space)
}

// RemoveFromRepo implements [Caller]. A service deletes only from its own
// DID's repo.
func (c Service) RemoveFromRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.DID == "" || repo != c.DID {
		return denied("a service deletes only from its own repo")
	}
	return access.notGroup(ctx, c.DID)
}

// ManageSpace implements [Caller]. Spaces are managed only through OAuth
// sessions.
func (c Service) ManageSpace(context.Context, habitat_syntax.SpaceURI, ManageOp) error {
	if _, err := c.access.ready(); err != nil {
		return err
	}
	return denied("service auth does not manage spaces")
}

// HoldAccess implements [Caller].
//
// A group's DID is not refused here, unlike everywhere else. A group session
// reaches the relationship methods through Atproto-Proxy, as the app's does
// to share a doc, so it arrives as service auth this host signed for the
// group, with the authorizer gone. Whether that session may have the token
// was decided when it was signed ([GroupSession.MintServiceAuth]): the
// receiver can no longer tell.
func (c Service) HoldAccess(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	return access.holdsAccess(ctx, c.DID, space, a)
}

// GroupMember implements [Caller].
func (c Service) GroupMember(ctx context.Context, group syntax.DID) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	return access.member(ctx, group, c.DID)
}

// GroupMethod implements [Caller].
func (c Service) GroupMethod(ctx context.Context, group syntax.DID, method syntax.NSID) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	return access.method(ctx, group, c.DID, method)
}

// MintServiceAuth implements [Caller]. Service auth is not exchanged for
// more service auth.
func (c Service) MintServiceAuth(context.Context, string, syntax.NSID) error {
	if _, err := c.access.ready(); err != nil {
		return err
	}
	return denied("service auth is signed only for an OAuth session")
}
