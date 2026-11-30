package atgrp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/spaces"
)

// ErrJoinClosed is returned for a join without an invite.
var ErrJoinClosed = errors.New("the group does not admit this join")

// Join admits member to group on a valid invite, which is consumed with the
// membership. Habitat groups admit by invitation only, whatever joinPolicy the
// group's config record says: without an invite, joining is [ErrJoinClosed]. A
// member who already has a membership gets it back unchanged, and their invite
// stays in place.
//
// Admission writes the group's side of membership only. The member confirms by
// writing their own confirmation.
func (s *Store) Join(
	ctx context.Context, group, member syntax.DID, invite string,
) (ref comatproto.ComAtprotoRepoStrongRefMain, err error) {
	if invite == "" {
		return ref, ErrJoinClosed
	}
	inviteURI, err := ParseBoundInvite(invite, group, member)
	if err != nil {
		return ref, err
	}
	err = s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		existing, err := tx2.GetMembership(ctx, group, member)
		if err == nil {
			ref = existing.Ref
			return nil
		} else if !errors.Is(err, spaces.ErrRecordNotFound) {
			return err
		}
		if err := consumeInvite(ctx, tx2.spaces, inviteURI, time.Now()); err != nil {
			return err
		}
		roles, err := tx2.DefaultRoles(ctx, group)
		if err != nil {
			return err
		}
		ref, err = tx2.createMembership(ctx, group, member, roles)
		return err
	})
	if err != nil {
		return comatproto.ComAtprotoRepoStrongRefMain{}, fmt.Errorf("join group: %w", err)
	}
	return ref, nil
}

// Leave deletes member's membership, which the group authored, and removes
// them from the writers of every group space that no longer grants them write.
// Leaving a group one isn't in is a no-op. The last administrator can't leave.
func (s *Store) Leave(ctx context.Context, group, member syntax.DID) error {
	err := s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		if err := tx2.deleteMembership(ctx, group, member); err != nil {
			return err
		}
		return tx2.ReconcileMemberWriters(ctx, group, member)
	})
	if err != nil {
		return fmt.Errorf("leave group: %w", err)
	}
	return nil
}
