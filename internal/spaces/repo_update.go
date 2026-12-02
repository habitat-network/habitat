package spaces

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	// maxUpdateClaim bounds how many updates one claim leases.
	maxUpdateClaim = 20
	// maxUpdateAttempts is how many times an update is attempted before it is
	// dropped.
	maxUpdateAttempts = 8
	// updateTTL is how long an update is kept before it is dropped.
	updateTTL = 24 * time.Hour
	// updateLease is how long a claimed update stays claimed.
	updateLease = 30 * time.Second
	// updateBackoff is the wait after the first failed attempt; each further
	// failure doubles it.
	updateBackoff = 15 * time.Second
)

// repoUpdate is a pending notifyRepoUpdate: the newest state of a repo in a
// space hosted elsewhere, which the space's authority has yet to be told. It
// is written in the same transaction as the repo's write, so a committed write
// is never left unannounced, and there is one per repo, replaced as the repo
// advances. Times are unix milliseconds, so they compare exactly.
type repoUpdate struct {
	// SpaceRef holds the parts of Space and is the key
	SpaceRef   habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo       syntax.DID                   `gorm:"primaryKey"`
	Rev        syntax.TID                   `gorm:"not null"`
	Data       []byte                       `gorm:"not null"`
	ReadyAt    int64                        `gorm:"not null;index"`
	LeaseUntil int64                        `gorm:"not null"`
	ExpiresAt  int64                        `gorm:"not null;index"`
	Attempts   int                          `gorm:"not null"`
}

func (repoUpdate) TableName() string { return "space_repo_updates" }

// RepoUpdate is a claimed notifyRepoUpdate to send to a space's authority.
// Keep it until [Store.CompleteRepoUpdate] returns.
type RepoUpdate struct {
	Space habitat_syntax.SpaceURI
	Repo  syntax.DID
	// Rev is the repo's revision and Data its commit digest, as the
	// notification reports them.
	Rev  syntax.TID
	Data []byte

	attempt    int
	leaseUntil int64
}

// UpdateOutcome is how an attempt to send a [RepoUpdate] went.
type UpdateOutcome int

const (
	// UpdateDelivered means the authority has the update.
	UpdateDelivered UpdateOutcome = iota + 1
	// UpdateRetry means the attempt failed in a way that may pass later.
	UpdateRetry
	// UpdatePermanentFailure means the authority will never accept the update.
	UpdatePermanentFailure
)

// enqueueRepoUpdate records that repo reached rev/data in a space hosted
// elsewhere, replacing an older pending update for the repo and clearing its
// backoff. An equal or newer pending one is left alone.
func enqueueRepoUpdate(
	tx *gorm.DB,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
	rev syntax.TID,
	data []byte,
	now time.Time,
) error {
	row := repoUpdate{
		SpaceRef:  habitat_syntax.ToModel(space),
		Repo:      repo,
		Rev:       rev,
		Data:      data,
		ReadyAt:   now.UnixMilli(),
		ExpiresAt: now.Add(updateTTL).UnixMilli(),
	}
	replaced := tx.Model(&repoUpdate{}).
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ? AND rev < ?", repo, rev).
		Updates(map[string]any{
			"rev": rev, "data": data, "ready_at": row.ReadyAt, "expires_at": row.ExpiresAt,
			"attempts": 0, "lease_until": 0,
		})
	if replaced.Error != nil {
		return fmt.Errorf("replace repo update: %w", replaced.Error)
	}
	if replaced.RowsAffected != 0 {
		return nil
	}
	var pending int64
	if err := tx.Model(&repoUpdate{}).
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ?", repo).
		Count(&pending).Error; err != nil {
		return fmt.Errorf("count repo updates: %w", err)
	}
	if pending != 0 {
		return nil
	}
	if err := tx.Create(&row).Error; err != nil {
		return fmt.Errorf("queue repo update: %w", err)
	}
	return nil
}

// ClaimRepoUpdates leases up to limit due notifyRepoUpdate calls: one per
// repo in a space hosted elsewhere, written through ApplyWrites, carrying its newest state. A
// lease lasts half a minute; the attempt is counted when it is claimed, and
// an update that has been attempted eight times, or is a day old, is
// dropped.
func (s *Store) ClaimRepoUpdates(
	ctx context.Context,
	now time.Time,
	limit int,
) ([]RepoUpdate, error) {
	at := now.UnixMilli()
	limit = max(0, min(limit, maxUpdateClaim))
	if limit == 0 {
		return nil, nil
	}
	var claimed []RepoUpdate
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.
			Where("expires_at <= ? OR (attempts >= ? AND lease_until <= ?)",
				at, maxUpdateAttempts, at).
			Delete(&repoUpdate{}).Error; err != nil {
			return err
		}
		var rows []repoUpdate
		if err := tx.
			Where("ready_at <= ? AND lease_until <= ? AND attempts < ?",
				at, at, maxUpdateAttempts).
			Order("ready_at").
			Limit(limit).
			Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			lease := min(now.Add(updateLease).UnixMilli(), row.ExpiresAt)
			// The attempt is charged before it is made, so a worker that keeps
			// crashing can't retry forever. The guard makes a concurrent claim
			// of the same row lose.
			res := tx.Model(&repoUpdate{}).
				Scopes(habitat_syntax.InSpace(row.SpaceRef.URI())).
				Where("repo = ? AND rev = ? AND attempts = ? AND lease_until = ?",
					row.Repo, row.Rev, row.Attempts, row.LeaseUntil).
				Updates(map[string]any{"attempts": row.Attempts + 1, "lease_until": lease})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				continue
			}
			claimed = append(claimed, RepoUpdate{
				Space: row.SpaceRef.URI(), Repo: row.Repo, Rev: row.Rev, Data: row.Data,
				attempt: row.Attempts + 1, leaseUntil: lease,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claim repo updates: %w", err)
	}
	return claimed, nil
}

// CompleteRepoUpdate settles a claimed update. It reports false, and does
// nothing, if the lease is no longer the current one: the repo advanced, or
// the lease expired. A retry backs off exponentially.
func (s *Store) CompleteRepoUpdate(
	ctx context.Context,
	update RepoUpdate,
	now time.Time,
	outcome UpdateOutcome,
) (bool, error) {
	if update.attempt < 1 || update.attempt > maxUpdateAttempts {
		return false, errors.New("invalid repo update lease")
	}
	at := now.UnixMilli()
	// Only the exact lease this caller holds is completed: a newer revision, or
	// a lease that has expired and been claimed again, is left alone.
	q := s.db.WithContext(ctx).Model(&repoUpdate{}).
		Scopes(habitat_syntax.InSpace(update.Space)).
		Where("repo = ? AND rev = ? AND attempts = ? AND lease_until = ? AND lease_until > ?",
			update.Repo, update.Rev, update.attempt, update.leaseUntil, at)
	var res *gorm.DB
	switch outcome {
	case UpdateDelivered, UpdatePermanentFailure:
		res = q.Delete(&repoUpdate{})
	case UpdateRetry:
		next := now.Add(updateBackoff << (update.attempt - 1)).UnixMilli()
		res = q.Where("expires_at > ?", next).Updates(map[string]any{
			"ready_at": next, "lease_until": 0,
		})
		if res.Error == nil && res.RowsAffected == 0 {
			// Out of time before the next attempt: nothing is left to try.
			res = s.db.WithContext(ctx).Model(&repoUpdate{}).
				Scopes(habitat_syntax.InSpace(update.Space)).
				Where("repo = ? AND rev = ? AND attempts = ? AND lease_until = ?",
					update.Repo, update.Rev, update.attempt, update.leaseUntil).
				Delete(&repoUpdate{})
		}
	default:
		return false, errors.New("invalid repo update outcome")
	}
	if res.Error != nil {
		return false, fmt.Errorf("complete repo update: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}
