package atgrp

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// hostWrittenSpaceType reports whether only host code writes and manages
// spaces of spaceType: a bridge space type, whose spaces the bridge host
// mirrors, or a host-reserved one such as the identity space. A group
// session never writes, creates, updates or deletes them.
func hostWrittenSpaceType(spaceType syntax.NSID) bool {
	return habitat_syntax.IsBridgeSpaceType(spaceType) ||
		habitat_syntax.IsHostReservedSpaceType(spaceType)
}

// ApplyGroupWrites applies writes to the group's own repo in space on behalf
// of authorizer, the member who authorized the group session whose token
// is token. Every write is checked against the token and the member's
// live roles, and the result is validated and its writers reconciled in the
// same transaction, so a failed check leaves nothing behind.
func (s *Store) ApplyGroupWrites(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	authorizer syntax.DID,
	token scope.Set,
	writes []spaces.Write,
) (results []spaces.WriteResult, err error) {
	if hostWrittenSpaceType(space.SpaceType()) {
		return nil, spaces.ErrReservedSpace
	}
	group := space.SpaceAuthority()
	err = s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		// Each put is authorized, and then applied, as the create or update
		// it is in this transaction: should the records change in between,
		// the write fails rather than doing what wasn't authorized.
		writes, err := tx2.resolvePuts(ctx, space, group, writes)
		if err != nil {
			return err
		}
		plan, err := tx2.AuthorizeGroupRecordWrites(ctx, space, authorizer, token, writes)
		if err != nil {
			return err
		}
		results, err = tx2.spaces.ApplyWrites(ctx, space, group, writes)
		if err != nil {
			return err
		}
		if err := tx2.ValidateGroupWriteResult(ctx, group, plan); err != nil {
			return err
		}
		if plan.ChangedRoles {
			uris, err := tx2.spaces.ListSpacesExcept(
				ctx,
				group,
				&group,
				habitat_syntax.BridgeSpaceTypePrefix,
			)
			if err != nil {
				return err
			}
			for _, uri := range uris {
				if err := tx2.reconcileSpaceWriters(ctx, uri); err != nil {
					return err
				}
			}
			return nil
		}
		for _, member := range plan.ChangedMembers {
			if err := tx2.ReconcileMemberWriters(ctx, group, member); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("apply group writes: %w", err)
	}
	return results, nil
}

// UpdateSpacePolicyAs replaces a group space's policy on behalf of authorizer,
// the member who authorized the group session, whose token grants token. The
// member must hold manage=update for the space in the token and in their live
// roles, and can't grant more than they hold. The members space keeps a way to
// administer the group.
func (s *Store) UpdateSpacePolicyAs(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	authorizer syntax.DID,
	token scope.Set,
	policy spaces.Policy,
) error {
	if hostWrittenSpaceType(uri.SpaceType()) {
		return spaces.ErrReservedSpace
	}
	group := uri.SpaceAuthority()
	if authorizer == "" || authorizer == group {
		return fmt.Errorf("%w: missing group session authorizer", ErrWriteForbidden)
	}
	if uri == MembersSpace(group) && !membersPolicyFixed(policy) {
		return ErrMembersSpaceFixed
	}
	err := s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		before, err := tx2.spaces.GetSpacePolicy(ctx, uri)
		if err != nil {
			return err
		}
		actor, err := tx2.LoadAccess(ctx, group, authorizer)
		if err != nil {
			return err
		}
		if !actor.SpacePermissions(uri, before).AllowsManage(uri, scope.ActionUpdate) ||
			!token.AllowsManage(uri, scope.ActionUpdate) {
			return fmt.Errorf("%w: insufficient scope to update the space", ErrWriteForbidden)
		}
		if err := checkNoNewBridgeGrants(before, policy); err != nil {
			return err
		}
		if err := tx2.ValidatePolicyChange(ctx, uri, actor, before, policy); err != nil {
			return err
		}
		if err := tx2.applySpacePolicy(ctx, uri, policy); err != nil {
			return err
		}
		if uri == MembersSpace(group) {
			ok, err := tx2.HasRecoveryMember(ctx, group)
			if err != nil {
				return err
			}
			if !ok {
				return ErrLastAdmin
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("update group space policy: %w", err)
	}
	return nil
}

// CreateSpaceAs creates a modality space in group, as [Store.CreateSpace]
// does, on behalf of authorizer, the member who authorized the group session,
// whose token grants token. The member must hold manage=create for the space
// in the token and in their live roles. Without skey, the space key isn't
// known until the space is made, so only a grant for any key allows it.
func (s *Store) CreateSpaceAs(
	ctx context.Context,
	group, authorizer syntax.DID,
	token scope.Set,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (uri habitat_syntax.SpaceURI, err error) {
	if habitat_syntax.IsAtgrpConfigurationSpaceType(spaceType) ||
		hostWrittenSpaceType(spaceType) {
		return "", spaces.ErrReservedSpace
	}
	if policy.Type != spaces.PolicyAtgrp {
		return "", fmt.Errorf("%w: expected a group policy", spaces.ErrUnsupportedPolicy)
	}
	asked := habitat_syntax.ConstructSpaceURI(group, spaceType, skey)
	// WithGroupTx answers ErrSpaceNotFound first for a caller that isn't a
	// group.
	err = s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		if authorizer == "" || authorizer == group {
			return fmt.Errorf("%w: missing group session authorizer", ErrWriteForbidden)
		}
		if !token.AllowsManage(asked, scope.ActionCreate) {
			return fmt.Errorf("%w: insufficient scope to create the space", ErrWriteForbidden)
		}
		if err := checkNoNewBridgeGrants(spaces.Policy{}, policy); err != nil {
			return err
		}
		tx2 := s.WithTx(tx)
		actor, err := tx2.LoadAccess(ctx, group, authorizer)
		if err != nil {
			return err
		}
		if !actor.Member || !actor.Permissions.AllowsManage(asked, scope.ActionCreate) {
			return fmt.Errorf("%w: authorizer may not create the space", ErrWriteForbidden)
		}
		uri, err = tx2.createSpace(ctx, group, spaceType, skey, policy)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("create group space: %w", err)
	}
	return uri, nil
}

// DeleteSpaceAs deletes a group's modality space, as [Store.DeleteSpace]
// does, on behalf of authorizer, the member who authorized the group session,
// whose token grants token. The member must hold manage=delete for the space
// in the token and in their live roles or the space's policy.
func (s *Store) DeleteSpaceAs(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	authorizer syntax.DID,
	token scope.Set,
) error {
	if habitat_syntax.IsAtgrpConfigurationSpaceType(uri.SpaceType()) ||
		hostWrittenSpaceType(uri.SpaceType()) {
		return spaces.ErrReservedSpace
	}
	group := uri.SpaceAuthority()
	if authorizer == "" || authorizer == group {
		return fmt.Errorf("%w: missing group session authorizer", ErrWriteForbidden)
	}
	if !token.AllowsManage(uri, scope.ActionDelete) {
		return fmt.Errorf("%w: insufficient scope to delete the space", ErrWriteForbidden)
	}
	err := s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		policy, err := tx2.spaces.GetSpacePolicy(ctx, uri)
		if err != nil {
			return err
		}
		actor, err := tx2.LoadAccess(ctx, group, authorizer)
		if err != nil {
			return err
		}
		if !actor.Member ||
			!actor.SpacePermissions(uri, policy).AllowsManage(uri, scope.ActionDelete) {
			return fmt.Errorf("%w: authorizer may not delete the space", ErrWriteForbidden)
		}
		return tx2.deleteSpace(ctx, uri)
	})
	if err != nil {
		return fmt.Errorf("delete group space: %w", err)
	}
	return nil
}
