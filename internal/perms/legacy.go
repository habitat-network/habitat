package perms

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// LegacyAccess answers access to legacy community.opensocial spaces, which
// pear's admin frontend still reads. It goes when the legacy groups do.
type LegacyAccess interface {
	// CheckPermission reports whether did may read space through its
	// community.opensocial.access record.
	CheckPermission(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
	) (bool, error)
	// ListMemberSpaces returns the community.opensocial.members spaces did
	// belongs to.
	ListMemberSpaces(ctx context.Context, did syntax.DID) ([]habitat_syntax.SpaceURI, error)
}

// WithLegacy returns a copy of s that also accepts legacy community.opensocial
// grants in reader and writer checks.
func (s *store) WithLegacy(legacy LegacyAccess) *store {
	scoped := *s
	scoped.legacy = legacy
	return &scoped
}

// legacyAccess reports whether legacy grants did the role, and otherwise the
// legacy members spaces did belongs to.
func (s *store) legacyAccess(
	ctx context.Context, did syntax.DID, space habitat_syntax.SpaceURI,
) (bool, []habitat_syntax.SpaceURI, error) {
	if s.legacy == nil {
		return false, nil, nil
	}
	allowed, err := s.legacy.CheckPermission(ctx, did, space)
	if err != nil || allowed {
		return allowed, nil, err
	}
	memberSpaces, err := s.legacy.ListMemberSpaces(ctx, did)
	return false, memberSpaces, err
}
