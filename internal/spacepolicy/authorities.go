package spacepolicy

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// AccessChecker reports whether user holds a on space. [access.Queries]
// implements it.
type AccessChecker interface {
	Check(
		ctx context.Context,
		user syntax.DID,
		a habitat_syntax.Access,
		space habitat_syntax.SpaceURI,
	) (bool, error)
}

// HostedAuthorities admits a space's owner DID and, for spaces owned by the
// host's own DID, the accounts holding manage:delete on them: those a
// relation names as the space's owner.
//
// createSpace used to create every space under the host DID and record its
// creator as an owner relationship, so those creators are the authorities
// of the spaces they created.
type HostedAuthorities struct {
	host   syntax.DID
	access AccessChecker
}

// NewHostedAuthorities returns the authorities of spaces on the host whose
// DID is host.
func NewHostedAuthorities(host syntax.DID, access AccessChecker) HostedAuthorities {
	return HostedAuthorities{host: host, access: access}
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
	ok, err := h.access.Check(ctx, did, habitat_syntax.AccessManageDelete, space)
	if err != nil {
		return false, fmt.Errorf("check owner access: %w", err)
	}
	return ok, nil
}
