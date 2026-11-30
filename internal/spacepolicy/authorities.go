package spacepolicy

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// OwnerRoleChecker reports whether did holds the relationship owner role on
// space. [perms.Store] implements it.
type OwnerRoleChecker interface {
	CheckUserHasSpaceRole(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) (bool, error)
}

// HostedAuthorities admits a space's owner DID and, for spaces owned by the
// host's own DID, the accounts holding the relationship owner role on them.
//
// createSpace used to create every space under the host DID and record its
// creator as an owner relationship, so those creators are the authorities
// of the spaces they created.
type HostedAuthorities struct {
	host  syntax.DID
	roles OwnerRoleChecker
}

// NewHostedAuthorities returns the authorities of spaces on the host whose
// DID is host.
func NewHostedAuthorities(host syntax.DID, roles OwnerRoleChecker) HostedAuthorities {
	return HostedAuthorities{host: host, roles: roles}
}

// IsAuthority implements [Authorities].
func (h HostedAuthorities) IsAuthority(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
) (bool, error) {
	if did == space.SpaceAuthority() {
		return true, nil
	}
	if space.SpaceAuthority() != h.host {
		return false, nil
	}
	ok, err := h.roles.CheckUserHasSpaceRole(ctx, did, space, habitat_syntax.SpaceRoleOwner)
	if err != nil {
		return false, fmt.Errorf("check owner role: %w", err)
	}
	return ok, nil
}
