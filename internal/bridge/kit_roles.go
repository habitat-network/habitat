package bridge

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var roleNamePattern = regexp.MustCompile(`^[a-z-]{1,64}$`)

// RoleID is the id of the role name of connection conn: "bridge-<conn>-<name>".
func RoleID(conn ConnectionID, name string) string {
	return habitat_syntax.BridgeRolePrefix + string(conn) + "-" + name
}

// KitRoles manages the roles the connection creates in its group. A role has
// no permissions: a space policy grants it read, and whoever holds it reads.
type KitRoles struct{ k *Kit }

// Roles returns the kit's roles part.
func (k *Kit) Roles() *KitRoles { return &KitRoles{k: k} }

// Ensure creates the role called name, which must match ^[a-z-]{1,64}$, if
// the connection does not have it, and returns its id. It has no permissions
// and is not a default role.
func (r *KitRoles) Ensure(ctx context.Context, name string) (string, error) {
	if !roleNamePattern.MatchString(name) {
		return "", fmt.Errorf("invalid role name %q: want %s", name, roleNamePattern)
	}
	k := r.k
	id := RoleID(k.conn.ID, name)
	err := k.write(ctx, func(tx *gorm.DB) error {
		err := tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&Role{Connection: k.conn.ID, RoleID: id}).Error
		if err != nil {
			return fmt.Errorf("record role: %w", err)
		}
		return k.deps.Groups.WithTx(tx).PutRole(ctx, k.conn.Group, id,
			atgrp_api.OrgAtgrpRole{DisplayName: name})
	})
	if err != nil {
		return "", fmt.Errorf("ensure role: %w", err)
	}
	return id, nil
}

// Assign gives m the role roleID, one of the connection's own. A member who
// has left the group since they were resolved is skipped.
func (r *KitRoles) Assign(ctx context.Context, m Member, roleID string) error {
	k := r.k
	err := k.write(ctx, func(tx *gorm.DB) error {
		if err := r.owned(ctx, tx, roleID); err != nil {
			return err
		}
		groups := k.deps.Groups.WithTx(tx)
		ok, err := groups.IsMember(ctx, k.conn.Group, m.did)
		if err != nil || !ok {
			return err
		}
		err = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&Grant{
			Connection: k.conn.ID, Target: roleID, Member: m.did, Kind: GrantKindRole,
		}).Error
		if err != nil {
			return fmt.Errorf("record grant: %w", err)
		}
		return groups.AddMemberRole(ctx, k.conn.Group, m.did, roleID)
	})
	if err != nil {
		return fmt.Errorf("assign role: %w", err)
	}
	return nil
}

// Unassign takes the role roleID, one of the connection's own, from did.
// It works for someone who has left the group, and for one who does not hold it.
func (r *KitRoles) Unassign(ctx context.Context, did syntax.DID, roleID string) error {
	k := r.k
	err := k.writeReaders(ctx, func(tx *gorm.DB, changed *readerChanges) error {
		// Grant rows first: see the lock order at [Store.RevokeMemberGrants].
		err := tx.Where("connection = ? AND target = ? AND member = ? AND kind = ?",
			k.conn.ID, roleID, did, GrantKindRole).Delete(&Grant{}).Error
		if err != nil {
			return err
		}
		if err := r.owned(ctx, tx, roleID); err != nil {
			return err
		}
		changed.everySpace()
		return k.deps.Groups.WithTx(tx).RemoveMemberRole(ctx, k.conn.Group, did, roleID)
	})
	if err != nil {
		return fmt.Errorf("unassign role: %w", err)
	}
	return nil
}

// Delete deletes a role the connection created, taking it from everyone who
// holds it.
func (r *KitRoles) Delete(ctx context.Context, roleID string) error {
	k := r.k
	err := k.writeReaders(ctx, func(tx *gorm.DB, changed *readerChanges) error {
		// Grant rows first: see the lock order at [Store.RevokeMemberGrants].
		err := tx.Where("connection = ? AND target = ? AND kind = ?",
			k.conn.ID, roleID, GrantKindRole).Delete(&Grant{}).Error
		if err != nil {
			return err
		}
		if err := r.owned(ctx, tx, roleID); err != nil {
			return err
		}
		changed.everySpace()
		if err := k.deps.Groups.WithTx(tx).DeleteRole(ctx, k.conn.Group, roleID); err != nil {
			return err
		}
		// Discovery walks a role's spaces; a deleted role has none.
		err = tx.Where(`"group" = ? AND role_id = ?`, k.conn.Group, roleID).
			Delete(&SpaceRole{}).Error
		if err != nil {
			return fmt.Errorf("delete space roles: %w", err)
		}
		return tx.Where("connection = ? AND role_id = ?", k.conn.ID, roleID).
			Delete(&Role{}).Error
	})
	if err != nil {
		return fmt.Errorf("delete role: %w", err)
	}
	return nil
}

// Holders returns the accounts that hold roleID, one of the connection's
// roles, by DID in order: those the connection's ledger has granted it who
// still hold it in the group. Someone who left the group and rejoined has lost
// the role, so is not listed, and the connector assigns it again. A role the
// connection never made has none. It reads, so is not fenced.
func (r *KitRoles) Holders(ctx context.Context, roleID string) ([]syntax.DID, error) {
	k := r.k
	ledger := []syntax.DID{}
	err := k.deps.DB.WithContext(ctx).Model(&Grant{}).
		Where("connection = ? AND target = ? AND kind = ?",
			k.conn.ID, roleID, GrantKindRole).
		Order("member").Pluck("member", &ledger).Error
	if err != nil {
		return nil, fmt.Errorf("list role holders: %w", err)
	}
	if len(ledger) == 0 {
		return ledger, nil
	}
	holders, err := k.deps.Groups.RoleHoldersAmong(ctx, k.conn.Group, roleID, ledger)
	if err != nil {
		return nil, fmt.Errorf("list role holders: %w", err)
	}
	return holders, nil
}

// owned returns ErrNotOwned unless the connection created roleID.
func (r *KitRoles) owned(ctx context.Context, tx *gorm.DB, roleID string) error {
	var row Role
	err := tx.WithContext(ctx).
		Where("connection = ? AND role_id = ?", r.k.conn.ID, roleID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("%w: role %s", ErrNotOwned, roleID)
	}
	return err
}
