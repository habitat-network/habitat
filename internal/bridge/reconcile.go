package bridge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	// reconcileSpaces is how many spaces of a connection one watchdog tick
	// reconciles, and reconcileRemovals how many orphaned grants it removes
	// at most. Later ticks carry on from where one stopped.
	reconcileSpaces   = 50
	reconcileRemovals = 100
	// reconcileBudget is how long one watchdog tick reconciles, across all
	// connections, of its hostDeadline: the stale checks and revocations
	// run before it.
	reconcileBudget = 3 * time.Minute
	// reconcileCursorKey is the bridge_state key of the last space a tick
	// finished reconciling.
	reconcileCursorKey = kitStatePrefix + "reconcile-after"
)

// reconcileTuples removes, from a bounded batch of conn's active memberspaces,
// the member list entries and relationship tuples that no member grant in the
// ledger accounts for. memberspace writes tuples outside the kit's
// transaction, so a crash can leave one behind a rolled-back grant or
// revocation. The gate already blocks such a tuple's holder only if they left
// the group; this removes the tuple itself.
//
// The ledger row of a grant is committed before its tuple is written, and a
// revocation removes the tuple before the row, so reading the tuples first
// and the ledger second never mistakes a grant in progress for an orphan.
// Each removal re-checks the ledger under a lock on the rows, in case a grant
// committed in between.
func (h *Host) reconcileTuples(ctx context.Context, conn Connection) error {
	if h.deps.Relations == nil || (conn.Suspended && conn.SuspendReason == SuspendReasonRemoved) {
		return nil // a removed connection's teardown removes everything
	}
	after, err := h.readReconcileCursor(ctx, conn.ID)
	if err != nil {
		return err
	}
	var batch []Space
	err = h.deps.DB.WithContext(ctx).
		Where("connection = ? AND state = ? AND policy_kind = ? AND space > ?",
			conn.ID, SpaceStateActive, spaces.PolicyMemberSpace, after).
		Order("space").Limit(h.reconcileSpaces).Find(&batch).Error
	if err != nil {
		return fmt.Errorf("list spaces to reconcile: %w", err)
	}
	budget := h.reconcileRemovals
	next := after
	finished := true
	for _, sp := range batch {
		removed, done, err := h.reconcileSpace(ctx, conn.ID, sp.Space, budget)
		if err != nil {
			return fmt.Errorf("reconcile %s: %w", sp.Space, err)
		}
		budget -= removed
		if !done {
			finished = false
			break
		}
		next = string(sp.Space)
	}
	if finished && len(batch) < h.reconcileSpaces {
		next = "" // every space was seen: start over next tick
	}
	return putState(h.deps.DB.WithContext(ctx), conn.ID, reconcileCursorKey, []byte(next))
}

func (h *Host) readReconcileCursor(ctx context.Context, id ConnectionID) (string, error) {
	var rows []State
	err := h.deps.DB.WithContext(ctx).
		Where("connection = ? AND key = ?", id, reconcileCursorKey).Find(&rows).Error
	if err != nil {
		return "", fmt.Errorf("read reconcile cursor: %w", err)
	}
	if len(rows) == 0 {
		return "", nil
	}
	return string(rows[0].Value), nil
}

// reconcileSpace removes up to budget of space's orphaned readers, and
// reports how many it removed and whether none is left.
func (h *Host) reconcileSpace(
	ctx context.Context, id ConnectionID, space habitat_syntax.SpaceURI, budget int,
) (removed int, done bool, err error) {
	deps := h.deps
	held, err := deps.Relations.ListUserSubjects(ctx, space, habitat_syntax.SpaceRoleReader)
	if err != nil {
		return 0, false, fmt.Errorf("list readers: %w", err)
	}
	entries, err := deps.Members(deps.DB.WithContext(ctx)).ListMembers(ctx, space)
	if err != nil {
		return 0, false, fmt.Errorf("list members: %w", err)
	}
	for _, e := range entries {
		held = append(held, e.DID)
	}
	held = slices.DeleteFunc(
		held,
		func(did syntax.DID) bool { return did == space.SpaceAuthority() },
	)
	slices.Sort(held)
	held = slices.Compact(held)
	if len(held) == 0 {
		return 0, true, nil
	}
	orphans, err := ungranted(deps.DB.WithContext(ctx), id, space, held, false)
	if err != nil {
		return 0, false, err
	}
	done = true
	if len(orphans) > budget {
		orphans, done = orphans[:budget], false
	}
	if len(orphans) == 0 {
		return 0, done, nil
	}
	// A Put racing this fails safe. Put commits a grant before it lists the
	// member, so a grant committed since the read above is seen here and
	// kept. If Put's grant commits only after this check, the entry removed
	// below is the one Put's second step writes again; and if that step
	// commits first and this removal after it, the member holds a grant with
	// no entry or tuple: narrower than the ledger, never wider, until the
	// connector's next Put lists them again.
	err = deps.transact(ctx, func(tx *gorm.DB) error {
		// A grant may have committed since the read above: keep it.
		still, err := ungranted(tx, id, space, orphans, true)
		if err != nil {
			return err
		}
		orphans = still
		if len(orphans) == 0 {
			return nil
		}
		err = deps.Members(tx).RemoveMembers(ctx, space, orphans)
		if errors.Is(err, spaces.ErrSpaceNotFound) {
			orphans = nil
			return nil // the space, and its tuples, are gone
		}
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("remove orphaned readers: %w", err)
	}
	if len(orphans) > 0 && deps.ReadersChanged != nil {
		deps.ReadersChanged.NotifyReadersChanged(ctx, space)
	}
	return len(orphans), done, nil
}

// ungranted returns those of dids the connection holds no member grant for on
// space, in order, locking the grant rows it finds when lock is set.
func ungranted(
	db *gorm.DB, id ConnectionID, space habitat_syntax.SpaceURI, dids []syntax.DID, lock bool,
) ([]syntax.DID, error) {
	q := db.Model(&Grant{}).
		Where("connection = ? AND target = ? AND kind = ? AND member IN ?",
			id, string(space), GrantKindMember, dids)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var granted []syntax.DID
	if err := q.Pluck("member", &granted).Error; err != nil {
		return nil, fmt.Errorf("list grants: %w", err)
	}
	return slices.DeleteFunc(slices.Clone(dids), func(did syntax.DID) bool {
		return slices.Contains(granted, did)
	}), nil
}
