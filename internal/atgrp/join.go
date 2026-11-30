package atgrp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ErrJoinClosed is returned when the group's policy doesn't admit the caller
// as they asked: they hold no valid invite and the group isn't open.
var ErrJoinClosed = errors.New("the group does not admit this join")

// Join admits member to group and returns their membership. A valid invite
// admits its recipient under any join policy, and is consumed with the
// membership. Without one, only an open group admits. A member who already has
// a membership gets it back unchanged, and their invite stays in place.
//
// Admission writes the group's side of membership only. The member confirms by
// writing their own confirmation.
func (s *Store) Join(
	ctx context.Context, group, member syntax.DID, invite string,
) (ref comatproto.ComAtprotoRepoStrongRefMain, err error) {
	// Parsed before the transaction, which an unparseable invite never needs.
	var inviteURI habitat_syntax.SpaceRecordURI
	if invite != "" {
		if inviteURI, err = ParseBoundInvite(invite, group, member); err != nil {
			return ref, err
		}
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
		if inviteURI != "" {
			if err := consumeInvite(ctx, tx2.spaces, inviteURI, time.Now()); err != nil {
				return err
			}
		} else {
			policy, err := tx2.joinPolicy(ctx, group)
			if err != nil {
				return err
			}
			if policy != JoinPolicyOpen {
				return ErrJoinClosed
			}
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

// joinPolicy reads the group's configured join policy.
func (s *Store) joinPolicy(ctx context.Context, group syntax.DID) (JoinPolicy, error) {
	meta := habitat_syntax.ConstructSpaceURI(group, habitat_syntax.AtgrpMetaSpaceType, "self")
	record, err := s.spaces.GetRecord(ctx, meta, group, ConfigCollection, "self")
	if err != nil {
		return "", fmt.Errorf("get group config: %w", err)
	}
	var config atgrp_api.OrgAtgrpConfig
	if err := decodeRecord(record.Value, ConfigCollection, &config); err != nil {
		return "", err
	}
	return JoinPolicy(config.JoinPolicy), nil
}
