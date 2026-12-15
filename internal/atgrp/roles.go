package atgrp

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ErrNotBridgeRole is returned when a trusted role helper is given a role id
// that is not a bridge role: they are the bridge host's path, and reach no
// other role.
var ErrNotBridgeRole = errors.New("not a bridge role")

// The trusted role helpers below are the only way bridge roles are created
// and assigned: a group session cannot touch them (see [ErrReservedRole]).
// Each runs in [Store.WithGroupTx], so a caller that holds a transaction
// joins it. They are limited to bridge roles, and a bridge role holds no
// permissions and delegates nothing: it only names a set of people that a
// space policy may grant read.

func checkBridgeRole(id string) error {
	if !ValidRoleID(id) {
		return fmt.Errorf("%w: invalid role ID %q", ErrInvalidRecord, id)
	}
	if !habitat_syntax.IsBridgeRoleID(id) {
		return fmt.Errorf("%w: %q", ErrNotBridgeRole, id)
	}
	return nil
}

// PutRole creates the bridge role roleID, or replaces it if it exists.
func (s *Store) PutRole(
	ctx context.Context, group syntax.DID, roleID string, role atgrp_api.OrgAtgrpRole,
) error {
	if err := checkBridgeRole(roleID); err != nil {
		return err
	}
	if len(role.DisplayName) > 640 || len(role.Description) > 20000 {
		return fmt.Errorf("%w: role exceeds size limits", ErrInvalidRecord)
	}
	if len(role.Permissions) > 0 || len(role.CanAssign) > 0 {
		return fmt.Errorf("%w: a bridge role holds no permissions", ErrInvalidRecord)
	}
	value, err := spaces.MarshalRecord(role)
	if err != nil {
		return err
	}
	return s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		action := spaces.WriteCreate
		if existing, err := tx2.getRole(ctx, group, roleID); err == nil {
			if reflect.DeepEqual(existing, wantRole(role)) {
				return nil
			}
			action = spaces.WriteUpdate
		} else if !errors.Is(err, spaces.ErrRecordNotFound) {
			return err
		}
		_, err := tx2.spaces.ApplyWrites(ctx, MembersSpace(group), group, []spaces.Write{{
			Action: action, Collection: RoleCollection,
			Rkey: syntax.RecordKey(roleID), Value: value,
		}})
		return err
	})
}

// wantRole is role as it reads back from the store: the record carries its own
// $type, and an empty list reads back as none.
func wantRole(role atgrp_api.OrgAtgrpRole) atgrp_api.OrgAtgrpRole {
	role.LexiconTypeID = "org.atgrp.role"
	role.Permissions, role.CanAssign = nil, nil
	return role
}

// DeleteRole deletes the bridge role roleID and takes it from every
// membership that holds it. A role that does not exist is a no-op.
func (s *Store) DeleteRole(ctx context.Context, group syntax.DID, roleID string) error {
	if err := checkBridgeRole(roleID); err != nil {
		return err
	}
	return s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		space := MembersSpace(group)
		collection := syntax.NSID(MembershipCollection)
		records, err := tx2.spaces.ListRecords(ctx, space, group, &collection)
		if err != nil {
			return err
		}
		for _, record := range records {
			membership, err := readMembership(space, &record)
			if err != nil {
				return err
			}
			if !slices.Contains(membership.Roles, roleID) {
				continue
			}
			roles := slices.DeleteFunc(slices.Clone(membership.Roles), func(r string) bool {
				return r == roleID
			})
			if err := tx2.putMembershipRoles(
				ctx, group, syntax.DID(record.Rkey), membership.CreatedAt, roles,
			); err != nil {
				return err
			}
		}
		_, err = tx2.getRole(ctx, group, roleID)
		if errors.Is(err, spaces.ErrRecordNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		_, err = tx2.spaces.ApplyWrites(ctx, space, group, []spaces.Write{{
			Action: spaces.WriteDelete, Collection: RoleCollection, Rkey: syntax.RecordKey(roleID),
		}})
		return err
	})
}

// AddMemberRole gives member the bridge role roleID. Holding it already is a
// no-op that writes nothing. The member must be in the group and the role must
// exist; a member holds at most 100 roles.
func (s *Store) AddMemberRole(
	ctx context.Context, group, member syntax.DID, roleID string,
) error {
	if err := checkBridgeRole(roleID); err != nil {
		return err
	}
	return s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		membership, err := tx2.GetMembership(ctx, group, member)
		if err != nil {
			return fmt.Errorf("get membership of %s: %w", member, err)
		}
		if slices.Contains(membership.Roles, roleID) {
			return nil
		}
		if _, err := tx2.getRole(ctx, group, roleID); err != nil {
			return fmt.Errorf("get role %q: %w", roleID, err)
		}
		roles := append(slices.Clone(membership.Roles), roleID)
		return tx2.putMembershipRoles(ctx, group, member, membership.CreatedAt, roles)
	})
}

// RemoveMemberRole takes the bridge role roleID from member. Not holding it,
// or not being in the group, is a no-op.
func (s *Store) RemoveMemberRole(
	ctx context.Context, group, member syntax.DID, roleID string,
) error {
	if err := checkBridgeRole(roleID); err != nil {
		return err
	}
	return s.WithGroupTx(ctx, group, func(tx *gorm.DB) error {
		tx2 := s.WithTx(tx)
		membership, err := tx2.GetMembership(ctx, group, member)
		if errors.Is(err, spaces.ErrRecordNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		if !slices.Contains(membership.Roles, roleID) {
			return nil
		}
		roles := slices.DeleteFunc(slices.Clone(membership.Roles), func(r string) bool {
			return r == roleID
		})
		return tx2.putMembershipRoles(ctx, group, member, membership.CreatedAt, roles)
	})
}

// putMembershipRoles rewrites member's membership with roles, keeping its
// creation time. Call within WithGroupTx.
func (s *Store) putMembershipRoles(
	ctx context.Context, group, member syntax.DID, createdAt string, roles []string,
) error {
	key, err := memberKey(group, member)
	if err != nil {
		return err
	}
	membership := atgrp_api.OrgAtgrpMembership{Roles: roles, CreatedAt: createdAt}
	if err := validateMembership(membership); err != nil {
		return err
	}
	value, err := spaces.MarshalRecord(membership)
	if err != nil {
		return err
	}
	_, err = s.spaces.ApplyWrites(ctx, MembersSpace(group), group, []spaces.Write{{
		Action: spaces.WriteUpdate, Collection: MembershipCollection, Rkey: key, Value: value,
	}})
	return err
}

// roleHoldersChunk bounds the membership records one query asks for.
const roleHoldersChunk = 500

// RoleHoldersAmong returns those of dids who are in group and hold the bridge
// role roleID right now, in the order given, without repeats. Someone who has
// left the group, or never held the role, is left out. It reads the
// memberships a chunk at a time, in one query each, and takes no lock.
func (s *Store) RoleHoldersAmong(
	ctx context.Context, group syntax.DID, roleID string, dids []syntax.DID,
) ([]syntax.DID, error) {
	if err := checkBridgeRole(roleID); err != nil {
		return nil, err
	}
	space := MembersSpace(group)
	held := []syntax.DID{}
	seen := make(map[syntax.DID]bool, len(dids))
	for chunk := range slices.Chunk(dids, roleHoldersChunk) {
		uris := make([]habitat_syntax.SpaceRecordURI, 0, len(chunk))
		byURI := make(map[habitat_syntax.SpaceRecordURI]syntax.DID, len(chunk))
		for _, did := range chunk {
			key, err := memberKey(group, did)
			if err != nil || seen[did] {
				continue // the group itself and malformed ids hold nothing
			}
			seen[did] = true
			uri := habitat_syntax.ConstructSpaceRecordURI(
				space, space.SpaceAuthority(), MembershipCollection, key)
			uris = append(uris, uri)
			byURI[uri] = did
		}
		records, err := s.spaces.GetRecords(ctx, uris)
		if err != nil {
			return nil, fmt.Errorf("get memberships: %w", err)
		}
		holding := make(map[syntax.DID]bool, len(records))
		for _, record := range records {
			membership, err := readMembership(space, &record)
			if err != nil || !slices.Contains(membership.Roles, roleID) {
				continue
			}
			uri := habitat_syntax.ConstructSpaceRecordURI(
				space, space.SpaceAuthority(), record.Collection, record.Rkey)
			holding[byURI[uri]] = true
		}
		for _, did := range chunk {
			if holding[did] {
				held = append(held, did)
				holding[did] = false
			}
		}
	}
	return held, nil
}
