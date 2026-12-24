package authn

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"

	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// Installation is an app acting on its own for Group, as one of the group's
// admins approved it. It does only what both its token's scopes and the
// approved ones allow right now, which is nothing once it is paused or
// removed.
//
// It names no account and is not a [GroupSession], so an endpoint that trusts
// a caller for its account alone refuses it. The group's account owns every
// one of the group's spaces, and would let the app past what was approved.
type Installation struct {
	Group syntax.DID
	// ID is the installation the token was issued for. Installing the app
	// again after removing it makes a new one.
	ID       groupactor.InstallationID
	ClientID groupactor.ClientID
	// Scopes are the operations the token grants.
	Scopes scope.Set

	access *Access
}

var _ Caller = Installation{}

// Subject implements [Caller]. An installation names no account.
func (Installation) Subject() (syntax.DID, bool) { return "", false }

// AsGroupSession implements [Caller].
func (Installation) AsGroupSession() (GroupSession, bool) { return GroupSession{}, false }

// AsGroupActor implements [Caller].
func (c Installation) AsGroupActor() (GroupActor, bool) { return c.groupActor(), true }

func (c Installation) groupActor() GroupActor {
	return GroupActor{
		Group:  c.Group,
		Actor:  groupactor.Installation{ID: c.ID, ClientID: c.ClientID},
		Scopes: c.Scopes,
	}
}

func (c Installation) bind(access *Access) Caller {
	c.access = access
	return c
}

func (c Installation) spanAttributes() []attribute.KeyValue {
	return []attribute.KeyValue{
		telemetry.Org(c.Group),
		telemetry.AppClientIDKey.String(string(c.ClientID)),
		telemetry.InstallationIDKey.String(string(c.ID)),
	}
}

// ReadSpace implements [Caller].
func (c Installation) ReadSpace(ctx context.Context, space habitat_syntax.SpaceURI) error {
	return c.groupActor().readSpace(ctx, c.access, space)
}

// DelegateRead implements [Caller]. The credential a delegation token buys is
// not checked again while it lasts, so it would outlive the installation.
func (c Installation) DelegateRead(_ context.Context, space habitat_syntax.SpaceURI) error {
	return c.groupActor().refused(space, "an installed app is not issued delegation tokens")
}

// Reads implements [Caller]. An app that is paused or removed is told that it
// is refused, not that there is nothing to read, or it would drop what it
// holds of spaces that are still there.
func (c Installation) Reads(ctx context.Context) (ReadGrant, error) {
	grant, err := c.groupActor().reads(ctx, c.access)
	if errors.Is(err, ErrDenied) {
		return ReadGrant{}, fmt.Errorf("%w: %w", ErrSessionRefused, err)
	}
	return grant, err
}

// WriteRepo implements [Caller]. An installation writes only the group's repo.
// Which records it may write there is checked with the write.
func (c Installation) WriteRepo(
	ctx context.Context, space habitat_syntax.SpaceURI, repo syntax.DID,
) error {
	return c.groupActor().writeRepo(ctx, c.access, space, repo)
}

// RemoveFromRepo implements [Caller]. An installation deletes only from the
// group's repo. Which records it may delete is checked with the write.
func (c Installation) RemoveFromRepo(
	ctx context.Context, space habitat_syntax.SpaceURI, repo syntax.DID,
) error {
	return c.groupActor().removeFromRepo(ctx, c.access, space, repo)
}

// ManageSpace implements [Caller]. An installation runs the spaces of its
// slice, but does not move them between hosts or remove their writers.
func (c Installation) ManageSpace(
	ctx context.Context, space habitat_syntax.SpaceURI, op ManageOp,
) error {
	switch op {
	case ManageCreate, ManageUpdate, ManageDelete, ManageGetSpace, ManageMembers:
		return c.groupActor().manageSpace(ctx, c.access, space, op)
	default:
		return c.groupActor().refused(space, "an installed app may not %s a space", op)
	}
}

// HoldAccess implements [Caller].
func (c Installation) HoldAccess(
	ctx context.Context, space habitat_syntax.SpaceURI, a habitat_syntax.Access,
) error {
	return c.groupActor().holdAccess(ctx, c.access, space, a)
}

// GroupMember implements [Caller]. An installation acts for the group, not
// for one of its members.
func (Installation) GroupMember(context.Context, syntax.DID) error {
	return denied("an installed app is not a member of the group")
}

// GroupMethod implements [Caller]. An installation holds no rpc: scopes.
func (Installation) GroupMethod(context.Context, syntax.DID, syntax.NSID) error {
	return denied("an installed app does not call a group's methods")
}

// MintServiceAuth implements [Caller]. Service auth is signed as the bare
// group, so its receiver could not tell it came from an app.
func (Installation) MintServiceAuth(context.Context, string, syntax.NSID) error {
	return denied("service auth is not signed for an installed app")
}
