package authn

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"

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

	access *Access
}

var _ Caller = GroupSession{}

// bridgedSpaceWrite is the denial of a group session that writes or manages
// a bridged space. The group's roles read a bridged space like any other, but
// only the connection that owns it changes it.
const bridgedSpaceWrite = "bridged spaces are written only by their connection"

// hostWrittenSpaceWrite is the denial of a group session that writes or
// manages a host-reserved space, such as the identity space. The group's
// attestations are made by the host alone.
const hostWrittenSpaceWrite = "identity links are written only by the host"

// hostOnlyRead is the denial of a group session that reads the identity
// space. The session acts as the group, the space's authority, which the
// enforcer admits; but a session is a member's app, and only host code reads
// the group's identity links.
const hostOnlyRead = "identity links are read only by the host"

// readByHostOnly reports whether space is read only by host code, so never
// through a group session.
func readByHostOnly(space habitat_syntax.SpaceURI) bool {
	return space.SpaceType() == habitat_syntax.IdentitySpaceType
}

// Subject implements [Caller].
func (c GroupSession) Subject() (syntax.DID, bool) { return c.Group, c.Group != "" }

// AsGroupSession implements [Caller].
func (c GroupSession) AsGroupSession() (GroupSession, bool) { return c, true }

func (c GroupSession) bind(access *Access) Caller {
	c.access = access
	return c
}

func (c GroupSession) spanAttributes() []attribute.KeyValue {
	return []attribute.KeyValue{telemetry.EndUser(c.Group)}
}

// permissions returns what the session may do right now in space: what both
// its token and its authorizer's current roles permit, which is nothing once
// the authorizer has left the group.
func (c GroupSession) permissions(
	ctx context.Context,
	access *Access,
	space habitat_syntax.SpaceURI,
) (scope.Set, error) {
	if c.Group == "" || c.Authorizer == "" || c.Authorizer == c.Group {
		return scope.Set{}, denied("the group session names no member who authorized it")
	}
	held, err := access.groups.SessionPermissions(ctx, c.Group, c.Authorizer, c.Scopes, space)
	if err != nil {
		return scope.Set{}, fmt.Errorf("load group session permissions: %w", err)
	}
	return held, nil
}

// insufficient is the denial of a session whose token and authorizer do not
// together allow what.
func (c GroupSession) insufficient(what string) error {
	return denied(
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
	if readByHostOnly(space) {
		return denied(hostOnlyRead)
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if held.ReadAccess(space) != scope.ReadAll {
		return c.insufficient("reading the space")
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
	if readByHostOnly(space) {
		return denied(hostOnlyRead)
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if held.ReadAccess(space) != scope.ReadAll {
		return c.insufficient("reading the space")
	}
	return nil
}

// Reads implements [Caller]. The session reads the spaces its group may
// read, each only as far as its token and its authorizer's current roles
// both allow, asked again as the read goes. It is refused outright once the
// authorizer is no longer a member.
func (c GroupSession) Reads(ctx context.Context) (ReadGrant, error) {
	access, err := c.access.ready()
	if err != nil {
		return ReadGrant{}, err
	}
	if c.Group == "" {
		return ReadGrant{}, denied("the group session names no group")
	}
	if err := access.member(ctx, c.Group, c.Authorizer); err != nil {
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
	if readByHostOnly(space) {
		return scope.ReadNone, nil
	}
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
	if habitat_syntax.IsBridgeSpaceType(space.SpaceType()) {
		return denied(bridgedSpaceWrite)
	}
	if habitat_syntax.IsHostReservedSpaceType(space.SpaceType()) {
		return denied(hostWrittenSpaceWrite)
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if !held.WritesIn(space) {
		return c.insufficient("writing in the space")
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
	if habitat_syntax.IsBridgeSpaceType(space.SpaceType()) {
		return denied(bridgedSpaceWrite)
	}
	if habitat_syntax.IsHostReservedSpaceType(space.SpaceType()) {
		return denied(hostWrittenSpaceWrite)
	}
	held, err := c.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if !held.WritesIn(space) {
		return c.insufficient("deleting from the space")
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
	// Reading a bridged space's policy stays allowed, as reading it does.
	if op != ManageGetSpace && habitat_syntax.IsBridgeSpaceType(space.SpaceType()) {
		return denied(bridgedSpaceWrite)
	}
	if op != ManageGetSpace && habitat_syntax.IsHostReservedSpaceType(space.SpaceType()) {
		return denied(hostWrittenSpaceWrite)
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
			return c.insufficient("creating the space")
		}
		return nil
	}
	rule, ok := op.rule()
	if !ok {
		return denied("unknown space operation")
	}
	if !rule.allowedBy(held, space) {
		return c.insufficient(op.String() + " on the space")
	}
	return access.policy(ctx, c.Group, space, rule.action)
}

// HoldRole implements [Caller]. The group must hold the relationship role,
// and the session must be allowed what the role is for: reading for a
// reader, writing for a writer, and updating the space for the rest.
func (c GroupSession) HoldRole(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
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
	switch role {
	case habitat_syntax.SpaceRoleReader:
		allowed = held.ReadAccess(space) == scope.ReadAll
	case habitat_syntax.SpaceRoleWriter:
		allowed = held.WritesIn(space)
	default:
		allowed = held.AllowsManage(space, scope.ActionUpdate)
	}
	if !allowed {
		return c.insufficient("acting as " + string(role) + " of the space")
	}
	return access.holdsRole(ctx, c.Group, space, role)
}

// GroupMember implements [Caller]. The session acts for a member of its own
// group only, while its authorizer remains one.
func (c GroupSession) GroupMember(ctx context.Context, group syntax.DID) error {
	access, err := c.access.ready()
	if err != nil {
		return err
	}
	if c.Group == "" || group != c.Group {
		return denied("a group session acts only for its own group")
	}
	return access.member(ctx, c.Group, c.Authorizer)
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
		return c.insufficient("calling " + method.String())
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
		return c.insufficient("calling " + rpcName(aud, lxm))
	}
	return nil
}
