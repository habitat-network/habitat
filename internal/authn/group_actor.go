package authn

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// GroupActor is a caller that may write as a group: a [GroupSession] or an
// [Installation]. Its methods are the rules both answer by, each asking what
// Scopes and Actor allow right now.
type GroupActor struct {
	Group syntax.DID
	// Actor is who acts for Group.
	Actor groupactor.Actor
	// Scopes are the operations the token grants.
	Scopes scope.Set
}

// names reports whether g names a group and who acts for it. The group's own
// account never does.
func (g GroupActor) names() bool {
	if g.Group == "" {
		return false
	}
	switch actor := g.Actor.(type) {
	case groupactor.Member:
		return actor.DID != "" && actor.DID != g.Group
	case groupactor.Installation:
		return actor.ID != "" && actor.ClientID != ""
	}
	return false
}

// permissions returns what g may do right now in space: what both its token
// and its actor's own access permit, which is nothing once the actor may no
// longer act for the group.
func (g GroupActor) permissions(
	ctx context.Context, access *Access, space habitat_syntax.SpaceURI,
) (scope.Set, error) {
	if !g.names() {
		return scope.Set{}, g.refused(space, "the token names nobody who may act for the group")
	}
	held, err := access.groups.SessionPermissions(ctx, g.Group, g.Actor, g.Scopes, space)
	if err != nil {
		return scope.Set{}, fmt.Errorf("load group actor permissions: %w", err)
	}
	return held, nil
}

// actsForGroup denies an actor that may not act for the group at all: a
// member who left or whose app is installed there, or an installation that
// is not active.
func (g GroupActor) actsForGroup(ctx context.Context, access *Access) error {
	if !g.names() {
		return denied("the token names nobody who may act for the group")
	}
	ok, err := access.groups.ActsForGroup(ctx, g.Group, g.Actor)
	if err != nil {
		return fmt.Errorf("check group actor: %w", err)
	}
	if !ok {
		return denied("%s may not act for the group", g.actorName())
	}
	return nil
}

// actorName names g's actor in a denial.
func (g GroupActor) actorName() string {
	switch actor := g.Actor.(type) {
	case groupactor.Member:
		return fmt.Sprintf("%q", actor.DID)
	case groupactor.Installation:
		return fmt.Sprintf("the installed app %q", actor.ClientID)
	}
	return "nobody"
}

// refused is a denial that comes from the token and actor alone:
// [ErrSessionRefused] when space is one of the group's, and a plain
// [ErrDenied] for another authority's space or a question about no space.
func (g GroupActor) refused(space habitat_syntax.SpaceURI, format string, args ...any) error {
	if g.Group == "" || space.SpaceAuthority() != g.Group {
		return denied(format, args...)
	}
	return fmt.Errorf("%w: %s", ErrSessionRefused, fmt.Sprintf(format, args...))
}

// insufficient is the denial of a token and actor that do not together allow
// what, in space if the question is about one.
func (g GroupActor) insufficient(space habitat_syntax.SpaceURI, what string) error {
	return g.refused(
		space,
		"the token's scopes and the current access of %s do not both allow %s",
		g.actorName(), what,
	)
}

func (g GroupActor) readSpace(
	ctx context.Context, a *Access, space habitat_syntax.SpaceURI,
) error {
	access, err := a.ready()
	if err != nil {
		return err
	}
	held, err := g.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if held.ReadAccess(space) != scope.ReadAll {
		return g.insufficient(space, "reading the space")
	}
	return access.policy(ctx, g.Group, space, spacepolicy.ActionRead)
}

// reads answers with the spaces the group may read, each only as far as g may
// read it, asked again as the read goes. It is refused outright once the
// actor may no longer act for the group.
func (g GroupActor) reads(ctx context.Context, a *Access) (ReadGrant, error) {
	access, err := a.ready()
	if err != nil {
		return ReadGrant{}, err
	}
	if err := g.actsForGroup(ctx, access); err != nil {
		return ReadGrant{}, err
	}
	return ReadGrant{
		Reader: g.Group, Limit: groupActorLimit{actor: g, access: access}, OneSpace: true,
	}, nil
}

// groupActorLimit is the [ReadLimit] of a group actor: what its token and its
// own access allow in each space at the time it is asked.
type groupActorLimit struct {
	actor  GroupActor
	access *Access
}

func (l groupActorLimit) ReadAccess(
	ctx context.Context, space habitat_syntax.SpaceURI,
) (scope.Read, error) {
	held, err := l.actor.permissions(ctx, l.access, space)
	if err != nil {
		return scope.ReadNone, err
	}
	return held.ReadAccess(space), nil
}

func (g GroupActor) writeRepo(
	ctx context.Context, a *Access, space habitat_syntax.SpaceURI, repo syntax.DID,
) error {
	if err := g.removeFromRepo(ctx, a, space, repo); err != nil {
		return err
	}
	return a.writePolicy(ctx, g.Group, space)
}

// removeFromRepo asks only whether g may write in space, where writeRepo also
// asks the space's policy.
func (g GroupActor) removeFromRepo(
	ctx context.Context, a *Access, space habitat_syntax.SpaceURI, repo syntax.DID,
) error {
	access, err := a.ready()
	if err != nil {
		return err
	}
	if g.Group == "" || repo != g.Group {
		return denied("only the group's own repo is written for it")
	}
	held, err := g.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if !held.WritesIn(space) {
		return g.insufficient(space, "writing in the space")
	}
	return nil
}

func (g GroupActor) manageSpace(
	ctx context.Context, a *Access, space habitat_syntax.SpaceURI, op ManageOp,
) error {
	access, err := a.ready()
	if err != nil {
		return err
	}
	held, err := g.permissions(ctx, access, space)
	if err != nil {
		return err
	}
	if op == ManageCreate {
		if space.SpaceAuthority() != g.Group {
			return denied("spaces are created for a group only under its own DID")
		}
		if !held.AllowsManage(space, scope.ActionCreate) {
			return g.insufficient(space, "creating the space")
		}
		return nil
	}
	rule, ok := op.rule()
	if !ok {
		return denied("unknown space operation")
	}
	if !rule.allowedBy(held, space) {
		return g.insufficient(space, op.String()+" on the space")
	}
	return access.policy(ctx, g.Group, space, rule.action)
}

// holdAccess asks that the group hold a, and that g be allowed what a is for:
// reading for read, writing for the write access, and updating or deleting
// the space for manage:update and manage:delete.
func (g GroupActor) holdAccess(
	ctx context.Context, rules *Access, space habitat_syntax.SpaceURI, a habitat_syntax.Access,
) error {
	access, err := rules.ready()
	if err != nil {
		return err
	}
	held, err := g.permissions(ctx, access, space)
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
		return g.insufficient(space, "holding "+string(a)+" on the space")
	}
	return access.holdsAccess(ctx, g.Group, space, a)
}
