package authn

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"

	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// GroupSession is a group's OAuth session, which a member authorized. It
// acts as Group, and never does more than Authorizer may right now.
//
// For every question, reads included and whatever the space's policy type:
// Authorizer must still be a member of Group, and both the token's scopes
// and Authorizer's current roles must allow the operation. The space's
// policy must also admit Group, which it always does for Group's own spaces.
type GroupSession struct {
	Group syntax.DID
	// Authorizer is the member who authorized the session.
	Authorizer syntax.DID
	// Scopes are the operations the token grants, the ceiling set from
	// Authorizer's roles when it was issued.
	Scopes scope.Set
	// ClientID is the OAuth client (the app) the session was issued to. It
	// names the app as a consumer of the group's credentials.
	ClientID string

	access *Access
}

var _ Caller = GroupSession{}

// Subject implements [Caller].
func (c GroupSession) Subject() (syntax.DID, bool) { return c.Group, c.Group != "" }

// AsGroupSession implements [Caller].
func (c GroupSession) AsGroupSession() (GroupSession, bool) { return c, true }

// AsGroupActor implements [Caller].
func (c GroupSession) AsGroupActor() (GroupActor, bool) { return c.groupActor(), true }

func (c GroupSession) groupActor() GroupActor {
	return GroupActor{Group: c.Group, Actor: c.Actor(), Scopes: c.Scopes}
}

// Actor is who the session acts for its group as: its authorizer, through
// its app. A session that names no authorizer may do nothing.
func (c GroupSession) Actor() groupactor.Actor {
	return groupactor.Member{DID: c.Authorizer, ClientID: groupactor.ClientID(c.ClientID)}
}

func (c GroupSession) bind(access *Access) Caller {
	c.access = access
	return c
}

func (c GroupSession) spanAttributes() []attribute.KeyValue {
	return []attribute.KeyValue{telemetry.EndUser(c.Group)}
}

// ReadSpace implements [Caller].
func (c GroupSession) ReadSpace(ctx context.Context, space habitat_syntax.SpaceURI) error {
	return c.groupActor().readSpace(ctx, c.access, space)
}

// DelegateRead implements [Caller]. The session asks as its group only for
// a space its token and its authorizer's current roles both let it read.
func (c GroupSession) DelegateRead(ctx context.Context, space habitat_syntax.SpaceURI) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	held, err := c.groupActor().permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if held.ReadAccess(space) != scope.ReadAll {
		return c.groupActor().insufficient(space, "reading the space")
	}
	return nil
}

// Reads implements [Caller]. The session reads the spaces its group may
// read, each only as far as its token and its authorizer's current roles
// both allow, asked again as the read goes. It is refused outright once the
// authorizer is no longer a member or the app is installed on the group.
func (c GroupSession) Reads(ctx context.Context) (ReadGrant, error) {
	return c.groupActor().reads(ctx, c.access)
}

// WriteRepo implements [Caller]. A group session writes only the group's
// repo. Which records it may write there is checked with the write.
func (c GroupSession) WriteRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	return c.groupActor().writeRepo(ctx, c.access, space, repo)
}

// RemoveFromRepo implements [Caller]. A group session deletes only from the
// group's repo, and only where its token and its authorizer's roles both
// allow writing. Which records it may delete is checked with the write.
func (c GroupSession) RemoveFromRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	return c.groupActor().removeFromRepo(ctx, c.access, space, repo)
}

// ManageSpace implements [Caller]. A group session creates spaces only under
// its group.
func (c GroupSession) ManageSpace(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	op ManageOp,
) error {
	return c.groupActor().manageSpace(ctx, c.access, space, op)
}

// HoldAccess implements [Caller].
func (c GroupSession) HoldAccess(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
) error {
	return c.groupActor().holdAccess(ctx, c.access, space, a)
}

// GroupMember implements [Caller]. The session acts for a member of its own
// group only, while its authorizer remains one and its app is not installed.
func (c GroupSession) GroupMember(ctx context.Context, group syntax.DID) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.Group == "" || group != c.Group {
		return denied("a group session acts only for its own group")
	}
	return c.groupActor().actsForGroup(ctx, access)
}

// GroupMethod implements [Caller].
func (c GroupSession) GroupMethod(
	ctx context.Context,
	group syntax.DID,
	method syntax.NSID,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.Group == "" || group != c.Group {
		return denied("a group session acts only for its own group")
	}
	held, err := c.groupActor().permissions(ctx, access, "")
	if err != nil {
		return err
	}
	if !held.Allows(scope.RPC{Method: scope.Selector(method), Aud: scope.Any}) {
		return c.groupActor().insufficient("", "calling "+method.String())
	}
	return nil
}

// MintServiceAuth implements [Caller]. The session is signed for as its
// group only for a call both its token and its authorizer's current roles
// allow, as an rpc: permission for lxm at aud. A group grants its roles the
// methods its sessions call as the group, such as the relationship methods,
// the same way it grants its own.
func (c GroupSession) MintServiceAuth(ctx context.Context, aud string, lxm syntax.NSID) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.Group == "" {
		return denied("the group session names no group")
	}
	held, err := c.groupActor().permissions(ctx, access, "")
	if err != nil {
		return err
	}
	if !held.Allows(rpcTo(aud, lxm)) {
		return c.groupActor().insufficient("", "calling "+rpcName(aud, lxm))
	}
	return nil
}
