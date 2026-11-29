package memberspace

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// RoleChecker resolves relationship roles. [perms.Store] implements it.
type RoleChecker interface {
	CheckUserHasSpaceRole(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) (bool, error)
}

// RelationshipMembers reads member lists from the relationship store, where
// putMembers records each member as a writer relationship (implying reader).
type RelationshipMembers struct {
	roles RoleChecker
}

// NewRelationshipMembers returns member lists backed by roles.
func NewRelationshipMembers(roles RoleChecker) RelationshipMembers {
	return RelationshipMembers{roles: roles}
}

// GetMember implements [Members]: a member reads with the reader role and
// writes with the writer role, and is on the list if it holds either.
func (r RelationshipMembers) GetMember(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
) (Member, bool, error) {
	read, err := r.roles.CheckUserHasSpaceRole(ctx, did, space, habitat_syntax.SpaceRoleReader)
	if err != nil {
		return Member{}, false, fmt.Errorf("check reader role: %w", err)
	}
	write, err := r.roles.CheckUserHasSpaceRole(ctx, did, space, habitat_syntax.SpaceRoleWriter)
	if err != nil {
		return Member{}, false, fmt.Errorf("check writer role: %w", err)
	}
	return Member{Read: read, Write: write}, read || write, nil
}
