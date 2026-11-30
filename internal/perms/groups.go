package perms

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// GroupMemberSpaces lists the org.atgrp members spaces of the groups a DID
// belongs to.
type GroupMemberSpaces interface {
	MemberSpaces(ctx context.Context, member syntax.DID) ([]habitat_syntax.SpaceURI, error)
}

// WithGroups extends opensocial so that ListMemberSpaces also returns the
// org.atgrp members spaces did belongs to. A spaceRelation that names an
// org.atgrp group's members space as its subject then grants its role to
// every member of that group, as it does for a community.opensocial org.
func WithGroups(opensocial OpenSocialStore, groups GroupMemberSpaces) OpenSocialStore {
	return withGroups{OpenSocialStore: opensocial, groups: groups}
}

type withGroups struct {
	OpenSocialStore
	groups GroupMemberSpaces
}

func (w withGroups) ListMemberSpaces(
	ctx context.Context, did syntax.DID,
) ([]habitat_syntax.SpaceURI, error) {
	legacy, err := w.OpenSocialStore.ListMemberSpaces(ctx, did)
	if err != nil {
		return nil, err
	}
	groups, err := w.groups.MemberSpaces(ctx, did)
	if err != nil {
		return nil, fmt.Errorf("list group member spaces: %w", err)
	}
	return append(legacy, groups...), nil
}
