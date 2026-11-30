package atgrp

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// IsGroup reports whether did is a group: an account with a members space.
func (s *Store) IsGroup(ctx context.Context, did syntax.DID) (bool, error) {
	return s.spaces.CheckSpaceExists(ctx, MembersSpace(did))
}

// IsMember reports whether actor is a confirmed member of group, so may
// authorize a session for it.
func (s *Store) IsMember(ctx context.Context, group, actor syntax.DID) (bool, error) {
	access, err := s.LoadAccess(ctx, group, actor)
	if err != nil {
		return false, err
	}
	return access.Member, nil
}

// About returns the group's public profile.
func (s *Store) About(ctx context.Context, group syntax.DID) (atgrp_api.OrgAtgrpAbout, error) {
	meta := habitat_syntax.ConstructSpaceURI(group, habitat_syntax.AtgrpMetaSpaceType, "self")
	record, err := s.spaces.GetRecord(ctx, meta, group, AboutCollection, "self")
	if err != nil {
		return atgrp_api.OrgAtgrpAbout{}, fmt.Errorf("get group about: %w", err)
	}
	var about atgrp_api.OrgAtgrpAbout
	if err := decodeRecord(record.Value, AboutCollection, &about); err != nil {
		return atgrp_api.OrgAtgrpAbout{}, err
	}
	return about, nil
}
