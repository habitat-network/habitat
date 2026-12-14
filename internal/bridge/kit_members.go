package bridge

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ErrNotMemberSpace is returned for member list calls on a space whose policy
// is not memberspace.
var ErrNotMemberSpace = errors.New("space does not use a member list")

// KitMembers grants and revokes read access on one memberspace the
// connection created, through the space's member list.
type KitMembers struct {
	k     *Kit
	space habitat_syntax.SpaceURI
}

// Members returns the member list part of the kit for space, which must be a
// memberspace the connection created.
func (k *Kit) Members(space habitat_syntax.SpaceURI) *KitMembers {
	return &KitMembers{k: k, space: space}
}

// Put grants each member read, and never write, on the space. A member who
// has left the group since they were resolved is skipped: they can be granted
// nothing, and a grant would outlive the revocation that followed their leaving.
//
// The ledger row of each grant is written and committed first, and the list
// entry and its relationship tuple (which memberspace writes outside any
// transaction) second. A crash between the two leaves a grant in the ledger
// that is not yet in effect, which a retry completes and
// [Store.RevokeMemberGrants] clears: access is never wider than the ledger.
func (m *KitMembers) Put(ctx context.Context, members []Member) error {
	k := m.k
	var granted []syntax.DID
	err := k.write(ctx, func(tx *gorm.DB) error {
		if err := m.check(ctx, tx); err != nil {
			return err
		}
		current, err := k.currentMembers(ctx, tx, members)
		if err != nil {
			return err
		}
		memberships, err := k.deps.Groups.WithTx(tx).MembershipsAmong(ctx, k.conn.Group, current)
		if err != nil {
			return fmt.Errorf("read memberships: %w", err)
		}
		for _, did := range current {
			// The grant is tied to the membership did holds now: a grant made
			// under an earlier membership (they left and rejoined) is renewed.
			err := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{
					{Name: "connection"}, {Name: "target"}, {Name: "member"},
				},
				DoUpdates: clause.AssignmentColumns([]string{"membership"}),
			}).Create(&Grant{
				Connection: k.conn.ID, Target: string(m.space), Member: did, Kind: GrantKindMember,
				Membership: memberships[did],
			}).Error
			if err != nil {
				return fmt.Errorf("record grant: %w", err)
			}
		}
		granted = current
		return nil
	})
	if err != nil {
		return fmt.Errorf("grant members: %w", err)
	}
	if len(granted) == 0 {
		return nil
	}
	err = k.write(ctx, func(tx *gorm.DB) error {
		if err := m.check(ctx, tx); err != nil {
			return err
		}
		// Lock the rows: a revocation that ran since (the member left) has
		// deleted them, and must not be undone.
		live, err := m.lockGrants(ctx, tx, granted)
		if err != nil {
			return err
		}
		var entries []memberspace.Entry
		for _, did := range live {
			ok, err := k.deps.Groups.WithTx(tx).IsMember(ctx, k.conn.Group, did)
			if err != nil {
				return err
			}
			if ok {
				entries = append(entries, memberspace.Entry{
					DID: did, Member: memberspace.Member{Read: true},
				})
			}
		}
		if len(entries) == 0 {
			return nil
		}
		return k.deps.Members(tx).PutMembers(ctx, m.space, entries)
	})
	if err != nil {
		return fmt.Errorf("grant members: %w", err)
	}
	return nil
}

// Remove takes each member's grant on the space away. A member the connection
// never granted is left alone.
func (m *KitMembers) Remove(ctx context.Context, members []Member) error {
	dids := make([]syntax.DID, 0, len(members))
	for _, member := range members {
		dids = append(dids, member.did)
	}
	return m.RemoveDIDs(ctx, dids)
}

// RemoveDIDs is [KitMembers.Remove] for people who no longer resolve, such as
// someone who left the group, and so can no longer be a [Member]. Only grants
// the connection made are removed. The relationship tuple memberspace keeps
// is revoked before the ledger row goes, so a crash in between leaves the
// ledger saying "granted" for access already gone.
func (m *KitMembers) RemoveDIDs(ctx context.Context, dids []syntax.DID) error {
	k := m.k
	err := k.writeReaders(ctx, func(tx *gorm.DB, changed *readerChanges) error {
		if err := m.check(ctx, tx); err != nil {
			return err
		}
		held, err := m.lockGrants(ctx, tx, dids)
		if err != nil {
			return err
		}
		if len(held) == 0 {
			return nil
		}
		if err := k.deps.Members(tx).RemoveMembers(ctx, m.space, held); err != nil {
			return fmt.Errorf("remove from member list: %w", err)
		}
		changed.space(m.space)
		return tx.Where("connection = ? AND target = ? AND kind = ? AND member IN ?",
			k.conn.ID, string(m.space), GrantKindMember, held).Delete(&Grant{}).Error
	})
	if err != nil {
		return fmt.Errorf("revoke members: %w", err)
	}
	return nil
}

// List returns everyone on the space's member list.
func (m *KitMembers) List(ctx context.Context) ([]syntax.DID, error) {
	k := m.k
	if err := m.check(ctx, k.deps.DB); err != nil {
		return nil, err
	}
	entries, err := k.deps.Members(k.deps.DB).ListMembers(ctx, m.space)
	if err != nil {
		return nil, err
	}
	dids := make([]syntax.DID, 0, len(entries))
	for _, entry := range entries {
		dids = append(dids, entry.DID)
	}
	return dids, nil
}

// check returns ErrNotOwned unless the connection created the space, and
// ErrNotMemberSpace unless it is a memberspace.
func (m *KitMembers) check(ctx context.Context, db *gorm.DB) error {
	k := m.k
	_, found, err := ownedSpace(ctx, db, "connection = ? AND space = ?", k.conn.ID, m.space)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrNotOwned, m.space)
	}
	policy, err := k.deps.Spaces.WithTx(db).GetSpacePolicy(ctx, m.space)
	if err != nil {
		return err
	}
	if policy.Type != spaces.PolicyMemberSpace {
		return fmt.Errorf("%w: %s is %s", ErrNotMemberSpace, m.space, policy.Type)
	}
	return nil
}

// lockGrants returns those of dids the connection holds a member grant for on
// the space, locking their ledger rows until the transaction ends (SQLite
// ignores the lock; its writers are serialized already).
func (m *KitMembers) lockGrants(
	ctx context.Context, tx *gorm.DB, dids []syntax.DID,
) ([]syntax.DID, error) {
	if len(dids) == 0 {
		return nil, nil
	}
	var held []syntax.DID
	err := tx.WithContext(ctx).Model(&Grant{}).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("connection = ? AND target = ? AND kind = ? AND member IN ?",
			m.k.conn.ID, string(m.space), GrantKindMember, dids).
		Order("member").Pluck("member", &held).Error
	if err != nil {
		return nil, fmt.Errorf("lock grants: %w", err)
	}
	return held, nil
}

// grantRevoked tells deps.ReadersChanged whose readers revoking g changed: a
// member grant's space, or every space of the connection for a role grant
// (the role may be granted on any of them).
func (d Deps) grantRevoked(ctx context.Context, g Grant) {
	if d.ReadersChanged == nil {
		return
	}
	switch g.Kind {
	case GrantKindMember:
		d.ReadersChanged.NotifyReadersChanged(ctx, habitat_syntax.SpaceURI(g.Target))
	case GrantKindRole:
		d.readersChanged(ctx, g.Connection)
	}
}

// currentMembers returns the distinct accounts of members that are members of
// the group now, in order.
func (k *Kit) currentMembers(
	ctx context.Context, tx *gorm.DB, members []Member,
) ([]syntax.DID, error) {
	var dids []syntax.DID
	for _, member := range members {
		if slices.Contains(dids, member.did) {
			continue
		}
		ok, err := k.deps.Groups.WithTx(tx).IsMember(ctx, k.conn.Group, member.did)
		if err != nil {
			return nil, fmt.Errorf("check group membership: %w", err)
		}
		if ok {
			dids = append(dids, member.did)
		}
	}
	return dids, nil
}

// RevokeMemberGrants removes every grant the connections of group made to
// member: their member list entries and their connection roles, with the
// ledger rows. It works for someone who is no longer in the group, and is
// idempotent. It needs no fence: it is the host's. Each grant is revoked in
// its own transaction, the access first and its row with it, so a failure
// leaves rows for a retry. The host itself calls
// [Store.RevokeFormerMemberGrants], which keeps what a member who rejoined
// was granted since.
//
// Lock order: every path that changes a grant's access takes the
// bridge_grants rows it changes (locking or deleting them) before the
// group's membership lock or a space's repo lock. This function locks the
// grant row, then removes the access; Roles.Unassign and Roles.Delete, and
// a space's removal or kind change, delete or lock their grant rows first
// likewise.
// A path that took the group or repo lock first could deadlock with it.
func (s *Store) RevokeMemberGrants(ctx context.Context, deps Deps, group, member syntax.DID) error {
	return s.revokeMemberGrants(ctx, deps, group, member, false)
}

// RevokeFormerMemberGrants removes the grants the connections of group made
// to member under a membership member does not hold now, as
// [Store.RevokeMemberGrants] does: every grant of someone who is not in the
// group, and, for someone who left and rejoined, those made before they
// rejoined. The host calls it when someone leaves the group, so that
// rejoining grants nothing until a connector grants again. Whether a grant
// was made under the current membership is read in the grant's own
// transaction, after its row is locked, so a revocation that runs late
// (after the member rejoined and a connector granted again) never undoes the
// new grant: a member grant carries the membership it was made under, and a
// role grant is current when the member's membership holds the role, since
// leaving drops the membership and the roles in it.
func (s *Store) RevokeFormerMemberGrants(
	ctx context.Context, deps Deps, group, member syntax.DID,
) error {
	return s.revokeMemberGrants(ctx, deps, group, member, true)
}

func (s *Store) revokeMemberGrants(
	ctx context.Context, deps Deps, group, member syntax.DID, keepCurrent bool,
) error {
	grants, err := s.GrantsForMember(ctx, group, member)
	if err != nil {
		return err
	}
	for _, g := range grants {
		revoked := false
		// The member list record memberspace publishes is announced only once
		// the revocation commits.
		err := deps.transact(ctx, func(tx *gorm.DB) error {
			var row Grant
			err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("connection = ? AND target = ? AND member = ?",
					g.Connection, g.Target, g.Member).
				Take(&row).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil // revoked meanwhile
			} else if err != nil {
				return err
			}
			if keepCurrent {
				current, err := grantedUnderCurrentMembership(
					ctx,
					deps.Groups.WithTx(tx),
					group,
					row,
				)
				if err != nil || current {
					return err
				}
			}
			switch row.Kind {
			case GrantKindMember:
				err = deps.Members(tx).RemoveMembers(
					ctx, habitat_syntax.SpaceURI(row.Target), []syntax.DID{member})
				if errors.Is(err, spaces.ErrSpaceNotFound) {
					err = nil // the space is gone, and its list with it
				}
			case GrantKindRole:
				err = deps.Groups.WithTx(tx).RemoveMemberRole(ctx, group, member, row.Target)
			default:
				err = fmt.Errorf("unknown grant kind %q", row.Kind)
			}
			if err != nil {
				return err
			}
			revoked = true
			return tx.Where("connection = ? AND target = ? AND member = ?",
				row.Connection, row.Target, row.Member).Delete(&Grant{}).Error
		})
		if err != nil {
			return fmt.Errorf("revoke %s grant on %s: %w", g.Kind, g.Target, err)
		}
		if revoked {
			deps.grantRevoked(ctx, g)
		}
	}
	return nil
}

// hasFormerGrants reports whether connections of group hold a grant to
// member made under a membership member does not hold now: one
// [Store.RevokeFormerMemberGrants] would revoke.
func (s *Store) hasFormerGrants(
	ctx context.Context, groups *atgrp.Store, group, member syntax.DID,
) (bool, error) {
	grants, err := s.GrantsForMember(ctx, group, member)
	if err != nil {
		return false, err
	}
	for _, g := range grants {
		current, err := grantedUnderCurrentMembership(ctx, groups, group, g)
		if err != nil {
			return false, err
		}
		if !current {
			return true, nil
		}
	}
	return false, nil
}

// grantedUnderCurrentMembership reports whether g was made under the
// membership its member holds now in group, its connection's group: a member grant
// stamped with that membership, or a role grant whose role that membership
// holds. Someone who is not a member holds no current grant.
func grantedUnderCurrentMembership(
	ctx context.Context, groups *atgrp.Store, group syntax.DID, g Grant,
) (bool, error) {
	m, err := groups.GetMembership(ctx, group, g.Member)
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("read membership: %w", err)
	}
	switch g.Kind {
	case GrantKindMember:
		return g.Membership != "" && g.Membership == m.CreatedAt, nil
	case GrantKindRole:
		return slices.Contains(m.Roles, g.Target), nil
	default:
		return false, nil
	}
}
