package spaces

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// spaceRepo is a space's writer set, the space-host side of the proposal's
// split: one row per repo that has written into the space, with the commit
// digest and rev it last reported. Hash is always the 32-byte digest. A writer
// with no [spaceRepoHead] is a remote writer: its records live on its own PDS,
// not in this space's spaceRecord table, so local-data reads (RepoSnapshot,
// ListRepoOps, RepoHead, RepoHeadCommit) hold nothing for it.
type spaceRepo struct {
	// SpaceRef holds the parts of Space and is the key
	SpaceRef habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo     syntax.DID                   `gorm:"primaryKey"`
	Hash     []byte
	Rev      syntax.TID
	// SpaceRev is the space revision at this repo's latest write, so listRepos
	// can return only the repos that changed since a given space revision.
	SpaceRev syntax.TID
	// Removed marks a repo the space authority took out of the writer set
	// with removeWriter. The row is kept as a tombstone so listWriters can
	// report the removal to syncers; any later write clears it.
	Removed   bool
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt
}

// remoteWriter is the SQL condition for a spaceRepo row, aliased alias, whose
// repo has no local head: a writer whose records live on its own PDS.
func remoteWriter(alias string) string {
	return `NOT EXISTS (
		SELECT 1 FROM space_repo_heads h
		WHERE h.space_owner = ` + alias + `.space_owner
			AND h.space_type = ` + alias + `.space_type
			AND h.space_skey = ` + alias + `.space_skey
			AND h.repo = ` + alias + `.repo)`
}

// RepoInfo holds a repo's DID and latest rev within a space
type RepoInfo struct {
	DID  syntax.DID
	Rev  string
	Hash []byte
	// SpaceRev is the space revision at the repo's latest write.
	SpaceRev syntax.TID
	// Removed reports the repo was removed from the writer set. Only
	// [Store.ListWritersSince] returns removed repos.
	Removed bool
}

// saveWriter persists a repo's reported commit digest and rev in the space's
// writer set, clearing any removal. A remote writer has only this row.
func saveWriter(
	tx *gorm.DB,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
	digest []byte,
	rev syntax.TID,
	spaceRev syntax.TID,
) error {
	return tx.Save(&spaceRepo{
		SpaceRef: habitat_syntax.ToModel(space),
		Repo:     repo,
		Hash:     digest,
		Rev:      rev,
		SpaceRev: spaceRev,
	}).Error
}

func (s *Store) ListRepos(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
) ([]RepoInfo, error) {
	_, repos, err := s.ListReposSince(ctx, uri, "")
	return repos, err
}

// ListReposSince returns the space's current revision and the repos that
// were written at a space revision after since; an empty since lists every
// repo. The space revision is read before the repos, so it never runs ahead
// of the returned data.
func (s *Store) ListReposSince(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	since syntax.TID,
) (syntax.TID, []RepoInfo, error) {
	return s.listRepos(ctx, uri, since, false)
}

// ListWritersSince is like ListReposSince but also returns repos removed
// from the writer set (with Removed set), so a syncer learns of removals.
func (s *Store) ListWritersSince(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	since syntax.TID,
) (syntax.TID, []RepoInfo, error) {
	return s.listRepos(ctx, uri, since, true)
}

// RemoveWriter takes repo out of the space's writer set at a fresh space
// revision. It does nothing if repo is not a writer. The repo is added
// back by its next write. Records the repo holds are untouched.
func (s *Store) RemoveWriter(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
) (err error) {
	ctx, span := tracer.Start(ctx, "spaces.RemoveWriter", trace.WithAttributes(
		telemetry.Space(uri),
		telemetry.Repo(repo),
	))
	defer func() { telemetry.End(span, err) }()
	ok, err := s.CheckSpaceExists(ctx, uri)
	if err != nil {
		return fmt.Errorf("failed to get space: %w", err)
	} else if !ok {
		return ErrSpaceNotFound
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, uri, repo); err != nil {
			return err
		}
		var current spaceRepo
		err := tx.Scopes(habitat_syntax.InSpace(uri)).Where("repo = ?", repo).First(&current).Error
		if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && current.Removed) {
			return nil
		} else if err != nil {
			return fmt.Errorf("load repo: %w", err)
		}
		prevSpaceRev, spaceRev, err := s.advanceSpaceRev(tx, uri)
		if err != nil {
			return err
		}
		if err := tx.Model(&spaceRepo{}).
			Scopes(habitat_syntax.InSpace(uri)).Where("repo = ?", repo).
			Updates(map[string]any{"removed": true, "space_rev": spaceRev}).Error; err != nil {
			return err
		}
		return s.dispatch.WriterRemoved.Emit(ctx, tx, spaceevents.WriterRemoved{
			Space: uri, Repo: repo, SpaceRev: spaceRev, PrevSpaceRev: prevSpaceRev,
		})
	})
}

// listRepos lists repos written after since, in ascending space revision.
// Removed repos are included only when includeRemoved is set.
func (s *Store) listRepos(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	since syntax.TID,
	includeRemoved bool,
) (syntax.TID, []RepoInfo, error) {
	var sp space
	err := s.db.WithContext(ctx).
		Scopes(spaceWhere(uri)).
		First(&sp).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil, ErrSpaceNotFound
	} else if err != nil {
		return "", nil, err
	}

	// The writer set and each repo's hash come straight from the cached hash
	// table, maintained incrementally by the write path — no record rescan.
	query := s.db.WithContext(ctx).Scopes(habitat_syntax.InSpace(uri))
	if since != "" {
		query = query.Where("space_rev > ?", since)
	}
	if !includeRemoved {
		query = query.Where("removed IS NULL OR removed = ?", false)
	}
	var rows []spaceRepo
	// The lexicon guarantees ascending spaceRev order; clients validate it.
	if err := query.Order("space_rev ASC, repo ASC").Find(&rows).Error; err != nil {
		return "", nil, err
	}

	repos := make([]RepoInfo, len(rows))
	for i, row := range rows {
		repos[i] = RepoInfo{
			DID:      row.Repo,
			Rev:      string(row.Rev),
			Hash:     row.Hash,
			SpaceRev: row.SpaceRev,
			Removed:  row.Removed,
		}
	}
	return sp.Rev, repos, nil
}

// RegisterRemoteWrite records that repo advanced to rev/hash on its own
// PDS, without this space host holding the record data locally. It is the
// space-host side of an inbound notifyWrite: a repo host whose PDS
// implements the spaces protocol natively calls notifyWrite directly
// rather than writing through PutRecord, so ListRepos would otherwise
// never learn about it. hash is the repo's reported commit digest (not a
// raw LtHash state, since this host never computed it). Forwards the
// notification to any syncers registered for repo, same as a local write.
// A rev at or behind the repo's tracked rev is ignored: nothing is saved
// or forwarded.
//
// Either way, a fetch of the writer's records is queued in the same
// transaction (one that finds the writer caught up does nothing), so a
// notification the writer's PDS retries also retries a fetch that gave up.
func (s *Store) RegisterRemoteWrite(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	rev syntax.TID,
	hash []byte,
) (err error) {
	ctx, span := tracer.Start(ctx, "spaces.RegisterRemoteWrite", trace.WithAttributes(
		telemetry.Space(uri),
		telemetry.Repo(repo),
		telemetry.Rev(rev.String()),
	))
	defer func() { telemetry.End(span, err) }()
	ok, err := s.CheckSpaceExists(ctx, uri)
	if err != nil {
		return fmt.Errorf("failed to get space: %w", err)
	} else if !ok {
		return ErrSpaceNotFound
	}

	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, uri, repo); err != nil {
			return err
		}
		// Revs are TIDs, which sort lexically in time order. A notification
		// at or behind the repo's tracked rev is late or replayed: ignore it
		// rather than roll the repo back, per the spaces proposal.
		report := spaceevents.RemoteWriteReported{Space: uri, Repo: repo, Rev: rev, Hash: hash}
		var current spaceRepo
		err := tx.Scopes(habitat_syntax.InSpace(uri)).Where("repo = ?", repo).First(&current).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("load repo: %w", err)
		} else if err != nil || current.Rev < rev {
			report.Advanced = true
			report.PrevSpaceRev, report.SpaceRev, err = s.advanceSpaceRev(tx, uri)
			if err != nil {
				return err
			}
			if err := saveWriter(tx, uri, repo, hash, rev, report.SpaceRev); err != nil {
				return err
			}
		}
		// A stale report is announced too: it moves nothing, but whoever
		// fetches the writer's records tries again on it.
		return s.dispatch.RemoteWriteReported.Emit(ctx, tx, report)
	})
	if err != nil {
		return fmt.Errorf("register remote write: %w", err)
	}
	return nil
}

// ImportWriters records the writers a space meta archive carries, for a
// space migrated here: each is tracked as a repo at the revision and
// commit data the archive reports, as for a repo registered by
// RegisterRemoteWrite, since its records are not held here until the
// repo's own account imports them. A repo this host already tracks is left
// as it is. The space's revision moves up to the newest of the writers', so
// revisions stay monotonic across the migration. Returns ErrSpaceNotFound
// if the space does not exist.
func (s *Store) ImportWriters(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	writers []MetaWriter,
) (err error) {
	ctx, span := tracer.Start(ctx, "spaces.ImportWriters", trace.WithAttributes(
		telemetry.Space(uri),
		attribute.Int("habitat.writers", len(writers)),
	))
	defer func() { telemetry.End(span, err) }()
	ok, err := s.CheckSpaceExists(ctx, uri)
	if err != nil {
		return fmt.Errorf("failed to get space: %w", err)
	} else if !ok {
		return ErrSpaceNotFound
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var newest syntax.TID
		for _, w := range writers {
			if err := lockRepo(tx, uri, w.DID); err != nil {
				return err
			}
			var current spaceRepo
			err := tx.Scopes(habitat_syntax.InSpace(uri)).
				Where("repo = ?", w.DID).
				First(&current).
				Error
			if err == nil {
				continue
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("load repo: %w", err)
			}
			if err := saveWriter(
				tx, uri, w.DID, w.Data, w.RepoRev, w.SpaceRev,
			); err != nil {
				return fmt.Errorf("save writer %s: %w", w.DID, err)
			}
			// Not an advance: the archive carries the writer at the revisions
			// it already had, so syncers have nothing new to follow, but its
			// records are still to be fetched.
			if err := s.dispatch.RemoteWriteReported.Emit(ctx, tx, spaceevents.RemoteWriteReported{
				Space: uri, Repo: w.DID, Rev: w.RepoRev, Hash: w.Data,
			}); err != nil {
				return fmt.Errorf("announce writer %s: %w", w.DID, err)
			}
			newest = max(newest, w.SpaceRev)
		}
		if newest == "" {
			return nil
		}
		// Revisions are TIDs, which sort in time order: only ever move up.
		return tx.Model(&space{}).
			Scopes(spaceWhere(uri)).Where("rev < ?", newest).
			Update("rev", newest).Error
	})
}

// ListSpaceRepos returns the DIDs of the repos in the space's writer set.
func (s *Store) ListSpaceRepos(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
) ([]syntax.DID, error) {
	repos, err := s.ListRepos(ctx, uri)
	if err != nil {
		return nil, err
	}
	dids := make([]syntax.DID, 0, len(repos))
	for _, r := range repos {
		dids = append(dids, r.DID)
	}
	return dids, nil
}
