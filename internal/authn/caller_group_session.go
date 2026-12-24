package authn

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"

	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy"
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

// permissions returns what the session may do right now in space: what both
// its token and its authorizer's current roles permit, which is nothing once
// the authorizer has left the group or the app is installed on it.
func (c GroupSession) permissions(
	ctx context.Context,
	access *Access,
	space habitat_syntax.SpaceURI,
) (scope.Set, error) {
	if c.Group == "" || c.Authorizer == "" || c.Authorizer == c.Group {
		return scope.Set{}, c.refused(space, "the group session names no member who authorized it")
	}
	held, err := access.groups.SessionPermissions(ctx, c.Group, c.Actor(), c.Scopes, space)
	if err != nil {
		return scope.Set{}, fmt.Errorf("load group session permissions: %w", err)
	}
	return held, nil
}

// actsForGroup denies a session whose authorizer is not a current member of
// its group, or whose app has an installation there.
func (c GroupSession) actsForGroup(ctx context.Context, access *Access) error {
	ok, err := access.groups.ActsForGroup(ctx, c.Group, c.Actor())
	if err != nil {
		return fmt.Errorf("check group session actor: %w", err)
	}
	if !ok {
		return denied(
			"%q is not a member of the group, or acts through an app installed on it", c.Authorizer)
	}
	return nil
}

// refused is a denial that comes from the session's token and authorizer
// alone: [ErrSessionRefused] when space is one of its group's, and a plain
// [ErrDenied] for another authority's space or a question about no space.
func (c GroupSession) refused(space habitat_syntax.SpaceURI, format string, args ...any) error {
	if c.Group == "" || space.SpaceAuthority() != c.Group {
		return denied(format, args...)
	}
	return fmt.Errorf("%w: %s", ErrSessionRefused, fmt.Sprintf(format, args...))
}

// insufficient is the denial of a session whose token and authorizer do not
// together allow what, in space if the question is about one.
func (c GroupSession) insufficient(space habitat_syntax.SpaceURI, what string) error {
	return c.refused(
		space,
		"the session's scopes and the current roles of %s do not both allow %s",
		c.Authorizer, what,
	)
}

// ReadSpace implements [Caller].
func (c GroupSession) ReadSpace(ctx context.Context, space habitat_syntax.SpaceURI) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if held.ReadAccess(space) != scope.ReadAll {
		return c.insufficient(space, "reading the space")
	}
	return access.policy(ctx, c.Group, space, spacepolicy.ActionRead)
}

// DelegateRead implements [Caller]. The session asks as its group only for
// a space its token and its authorizer's current roles both let it read.
func (c GroupSession) DelegateRead(ctx context.Context, space habitat_syntax.SpaceURI) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if held.ReadAccess(space) != scope.ReadAll {
		return c.insufficient(space, "reading the space")
	}
	return nil
}

// Reads implements [Caller]. The session reads the spaces its group may
// read, each only as far as its token and its authorizer's current roles
// both allow, asked again as the read goes. It is refused outright once the
// authorizer is no longer a member or the app is installed on the group.
func (c GroupSession) Reads(ctx context.Context) (ReadGrant, error) {
	access, err := c.access.ready()
	if err != nil {
		return ReadGrant{}, err
	}
	if c.Group == "" {
		return ReadGrant{}, denied("the group session names no group")
	}
	if err := c.actsForGroup(ctx, access); err != nil {
		return ReadGrant{}, err
	}
	return ReadGrant{Reader: c.Group, Limit: groupSessionLimit{session: c, access: access}}, nil
}

// groupSessionLimit is the [ReadLimit] of a group session: what its token
// and its authorizer's roles allow in each space at the time it is asked.
type groupSessionLimit struct {
	session GroupSession
	access  *Access
}

func (l groupSessionLimit) ReadAccess(
	ctx context.Context, space habitat_syntax.SpaceURI,
) (scope.Read, error) {
	held, err := l.session.permissions(ctx, l.access, space)
	if err != nil {
		return scope.ReadNone, err
	}
	return held.ReadAccess(space), nil
}

// WriteRepo implements [Caller]. A group session writes only the group's
// repo. Which records it may write there is checked with the write.
func (c GroupSession) WriteRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.Group == "" || repo != c.Group {
		return denied("a group session writes only the group's repo")
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if !held.WritesIn(space) {
		return c.insufficient(space, "writing in the space")
	}
	return access.writePolicy(ctx, c.Group, space)
}

// RemoveFromRepo implements [Caller]. A group session deletes only from the
// group's repo, and only where its token and its authorizer's roles both
// allow writing. Which records it may delete is checked with the write.
func (c GroupSession) RemoveFromRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.Group == "" || repo != c.Group {
		return denied("a group session deletes only from the group's repo")
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if !held.WritesIn(space) {
		return c.insufficient(space, "deleting from the space")
	}
	return nil
}

// ManageSpace implements [Caller]. A group session creates spaces only under
// its group.
func (c GroupSession) ManageSpace(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	op ManageOp,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if op == ManageCreate {
		if space.SpaceAuthority() != c.Group {
			return denied("a group session creates spaces only under its group")
		}
		if !held.AllowsManage(space, scope.ActionCreate) {
			return c.insufficient(space, "creating the space")
		}
		return nil
	}
	rule, ok := op.rule()
	if !ok {
		return denied("unknown space operation")
	}
	if !rule.allowedBy(held, space) {
		return c.insufficient(space, op.String()+" on the space")
	}
	return access.policy(ctx, c.Group, space, rule.action)
}

// HoldAccess implements [Caller]. The group must hold a, and the session must
// be allowed what a is for: reading for read, writing for the write access,
// and updating or deleting the space for manage:update and manage:delete.
func (c GroupSession) HoldAccess(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	var allowed bool
	switch a {
	case habitat_syntax.AccessRead:
		allowed = held.ReadAccess(space) == scope.ReadAll
	case habitat_syntax.AccessManageUpdate:
		allowed = held.AllowsManage(space, scope.ActionUpdate)
	case habitat_syntax.AccessManageDelete:
		allowed = held.AllowsManage(space, scope.ActionDelete)
	default:
		allowed = held.WritesIn(space)
	}
	if !allowed {
		return c.insufficient(space, "holding "+string(a)+" on the space")
	}
	return access.holdsAccess(ctx, c.Group, space, a)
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
	return c.actsForGroup(ctx, access)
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
	held, err := c.permissions(ctx, access, "")
	if err != nil {
		return err
	}
	if !held.Allows(scope.RPC{Method: scope.Selector(method), Aud: scope.Any}) {
		return c.insufficient("", "calling "+method.String())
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
	held, err := c.permissions(ctx, access, "")
	if err != nil {
		return err
	}
	if !held.Allows(rpcTo(aud, lxm)) {
		return c.insufficient("", "calling "+rpcName(aud, lxm))
	}
	return nil
}
