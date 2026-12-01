package atgrp

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ApplyGroupWrites applies writes to the group's own repo in space on behalf
// of authorizer, the member who authorized the group session whose token
// carries scopes. Every write is checked against the token and the member's
// live roles, and the result is validated and its writers reconciled in the
// same transaction, so a failed check leaves nothing behind.
func (s *Store) ApplyGroupWrites(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	authorizer syntax.DID,
	scopes []string,
	writes []spaces.Write,
) (results []spaces.WriteResult, err error) {
	group := space.SpaceAuthority()
	err = s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		plan, err := tx2.AuthorizeGroupRecordWrites(ctx, space, authorizer, scopes, writes)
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
			uris, err := tx2.spaces.ListSpaces(ctx, group, &group, nil)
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
// the member who authorized the group session whose token carries scopes. The
// member must hold manage=update for the space in the token and in their live
// roles, and can't grant more than they hold. The members space keeps a way to
// administer the group.
func (s *Store) UpdateSpacePolicyAs(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	authorizer syntax.DID,
	scopes []string,
	policy spaces.Policy,
) error {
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
		if !actor.SpacePermissions(uri, before).AllowsManage(uri, "update") ||
			!ParsePermissions(group, scopes).AllowsManage(uri, "update") {
			return fmt.Errorf("%w: insufficient scope to update the space", ErrWriteForbidden)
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
