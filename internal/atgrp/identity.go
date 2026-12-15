package atgrp

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// identitySpaceKey is the key of every group's identity space.
const identitySpaceKey habitat_syntax.SpaceKey = "self"

// IdentitySpace returns the URI of group's identity space, which holds the
// group's identity link records. Only host code writes into it.
func IdentitySpace(group syntax.DID) habitat_syntax.SpaceURI {
	return habitat_syntax.ConstructSpaceURI(
		group, habitat_syntax.IdentitySpaceType, identitySpaceKey,
	)
}

// identitySpacePolicy is the identity space's policy: unlisted, and no role
// is granted anything. Only host code, through spaces.Store, reads and writes
// the space; the enforcer admits only its authority there whatever the
// stored policy says (spacepolicy.DenyHostOnly).
func identitySpacePolicy() spaces.Policy {
	return spaces.Policy{Type: spaces.PolicyAtgrp, Unlisted: true}
}

// EnsureIdentitySpace creates group's identity space if it does not exist and
// returns its URI. It is for host code: the guarded group entry points refuse
// the identity space type. The space is host-only and unlisted. A space
// stored with another policy (the admin read grant it was first created
// with) gets the host-only one back.
func (s *Store) EnsureIdentitySpace(
	ctx context.Context, group syntax.DID,
) (habitat_syntax.SpaceURI, error) {
	uri := IdentitySpace(group)
	policy := identitySpacePolicy()
	err := s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		exists, err := tx2.spaces.CheckSpaceExists(ctx, uri.AtSpace())
		if err != nil {
			return err
		}
		if exists {
			stored, err := tx2.spaces.GetSpacePolicy(ctx, uri)
			if err != nil {
				return err
			}
			if stored.Type == policy.Type && len(stored.Grants) == 0 &&
				stored.Unlisted && !stored.PublicRead {
				return nil
			}
			return tx2.applySpacePolicy(ctx, uri, policy)
		}
		_, err = tx2.createSpace(
			ctx, group, habitat_syntax.IdentitySpaceType, identitySpaceKey, policy,
		)
		return err
	})
	if err != nil && !errors.Is(err, spaces.ErrSpaceAlreadyExists) {
		return "", fmt.Errorf("ensure identity space: %w", err)
	}
	return uri, nil
}
