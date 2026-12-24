package authn

import (
	"context"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// SpaceCredential is a space credential: it reads the one space its
// authority issued it for, identifies no account, and may do nothing else.
type SpaceCredential struct {
	Space habitat_syntax.SpaceURI
	// Audience is the verified Atproto-Space-Audience the credential was
	// presented for.
	Audience string
	// ExpiresAt is when the credential expires, so when a long-lived request
	// opened with it, such as a subscribe stream, must end.
	ExpiresAt time.Time

	access *Access
}

var _ Caller = SpaceCredential{}

// Subject implements [Caller]. A space credential identifies no account.
func (SpaceCredential) Subject() (syntax.DID, bool) { return "", false }

// AsGroupSession implements [Caller].
func (SpaceCredential) AsGroupSession() (GroupSession, bool) { return GroupSession{}, false }

// AsGroupActor implements [Caller].
func (SpaceCredential) AsGroupActor() (GroupActor, bool) { return GroupActor{}, false }

func (c SpaceCredential) bind(access *Access) Caller {
	c.access = access
	return c
}

func (c SpaceCredential) spanAttributes() []attribute.KeyValue {
	return []attribute.KeyValue{telemetry.Space(c.Space)}
}

// refuse denies what, which no space credential may do.
func (c SpaceCredential) refuse(what string) error {
	if _, err := c.access.ready(); err != nil {
		return err
	}
	return denied("a space credential only reads its space: it does not %s", what)
}

// ReadSpace implements [Caller]: a credential reads exactly its own space.
func (c SpaceCredential) ReadSpace(_ context.Context, space habitat_syntax.SpaceURI) error {
	if _, err := c.access.ready(); err != nil {
		return err
	}
	if c.Space == "" || space != c.Space {
		return ErrCredentialMismatch
	}
	return nil
}

// DelegateRead implements [Caller].
func (c SpaceCredential) DelegateRead(context.Context, habitat_syntax.SpaceURI) error {
	return c.refuse("ask for delegation tokens")
}

// Reads implements [Caller]: a credential reads its own space, until it
// expires.
func (c SpaceCredential) Reads(context.Context) (ReadGrant, error) {
	if _, err := c.access.ready(); err != nil {
		return ReadGrant{}, err
	}
	if c.Space == "" {
		return ReadGrant{}, denied("the space credential names no space")
	}
	return ReadGrant{Space: c.Space, ExpiresAt: c.ExpiresAt}, nil
}

// WriteRepo implements [Caller].
func (c SpaceCredential) WriteRepo(context.Context, habitat_syntax.SpaceURI, syntax.DID) error {
	return c.refuse("write")
}

// RemoveFromRepo implements [Caller].
func (c SpaceCredential) RemoveFromRepo(
	context.Context, habitat_syntax.SpaceURI, syntax.DID,
) error {
	return c.refuse("write")
}

// ManageSpace implements [Caller].
func (c SpaceCredential) ManageSpace(context.Context, habitat_syntax.SpaceURI, ManageOp) error {
	return c.refuse("manage spaces")
}

// HoldAccess implements [Caller]. A credential reads its own space, so there
// it holds read, which lets a service syncing the space read who holds what
// in it. It holds nothing else.
func (c SpaceCredential) HoldAccess(
	ctx context.Context, space habitat_syntax.SpaceURI, a habitat_syntax.Access,
) error {
	if a != habitat_syntax.AccessRead {
		return c.refuse("hold " + string(a))
	}
	return c.ReadSpace(ctx, space)
}

// GroupMember implements [Caller].
func (c SpaceCredential) GroupMember(context.Context, syntax.DID) error {
	return c.refuse("act for a group member")
}

// GroupMethod implements [Caller].
func (c SpaceCredential) GroupMethod(context.Context, syntax.DID, syntax.NSID) error {
	return c.refuse("call group methods")
}

// MintServiceAuth implements [Caller].
func (c SpaceCredential) MintServiceAuth(context.Context, string, syntax.NSID) error {
	return c.refuse("have service auth signed")
}
