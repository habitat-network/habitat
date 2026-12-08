package spaces

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spacecommit"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// spaceRepoHead caches the LtHash of a repo this host holds records for, so
// reads (listRepoOps, getLatestCommit) don't rescan every record. State is the
// 2048-byte LtHash buffer, maintained incrementally in the write path (folded
// in on put, out on delete). Rev is the repo's latest write revision. The row
// outlives the repo's last record: per the spaces proposal a cleared repo
// stays in the writer set and answers with the empty (all-zero) state at its
// new rev.
//
// It is the repo-host side of the proposal's split. A repo whose records live
// on its own PDS has a [spaceRepo] writer row and no head.
type spaceRepoHead struct {
	// SpaceRef holds the parts of Space and is the key
	SpaceRef  habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo      syntax.DID                   `gorm:"primaryKey"`
	Hash      []byte
	Rev       syntax.TID
	UpdatedAt time.Time
}

// RepoHead is a repo's latest oplog revision within a space. See
// [Store.ListRepoHeads].
type RepoHead struct {
	Space habitat_syntax.SpaceURI
	Repo  syntax.DID
	Rev   syntax.TID
}

// RepoHead returns a repo's current head revision and LtHash commit hash.
// found is false when the repo has never been written in the space; a
// repo whose records were all deleted is found, with the empty digest.
func (s *Store) RepoHead(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
) (revision string, sum []byte, found bool, err error) {
	h, rev, found, err := loadRepoHash(s.db.WithContext(ctx), uri, repo)
	if err != nil {
		return "", nil, false, fmt.Errorf("repo head: %w", err)
	}
	if !found {
		return "", nil, false, nil
	}
	return rev.String(), h.Sum(), true, nil
}

// loadRepoHash reads a repo's cached LtHash state and rev, or the zero hash and
// empty rev (found=false) when no row exists yet.
func loadRepoHash(
	tx *gorm.DB,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
) (spacecommit.LtHash, syntax.TID, bool, error) {
	var row spaceRepoHead
	err := tx.
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ?", repo).
		First(&row).
		Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// No head: the repo was never written here, or is a remote writer
		// whose records this host doesn't hold. Writes rebuild the state
		// instead; see loadRepoHashForWrite.
		return spacecommit.LtHash{}, "", false, nil
	}
	if err != nil {
		return spacecommit.LtHash{}, "", false, err
	}
	return spacecommit.Load(row.Hash), row.Rev, true, nil
}

// loadRepoHashForWrite reads the LtHash state a local write folds into, and
// the repo's latest rev, which the write's revs must sort after. With no
// local state cached (no head, as for a remote writer, which has only a
// digest its own PDS reported), both are rebuilt from the records this host
// holds for the repo. That is the empty state for a repo never written here,
// but a repo written here before its PDS reported it still has those records,
// and the commit must cover every record the repo serves.
func loadRepoHashForWrite(
	tx *gorm.DB,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
) (spacecommit.LtHash, syntax.TID, error) {
	h, head, found, err := loadRepoHash(tx, space, repo)
	if err != nil || found {
		return h, head, err
	}
	// Unscoped: a deleted record's tombstone is an op too, and the next rev
	// must pass it.
	var rows []spaceRecord
	if err := tx.Unscoped().
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ?", repo).
		Select("collection", "rkey", "cid", "rev", "deleted_at").
		Find(&rows).Error; err != nil {
		return spacecommit.LtHash{}, "", fmt.Errorf("rebuild repo hash: %w", err)
	}
	for _, row := range rows {
		head = max(head, row.Rev)
		if !row.DeletedAt.Valid {
			h.Add(spacecommit.RecordElement(row.Collection, row.Rkey, row.Cid))
		}
	}
	return h, head, nil
}

// saveRepoHash persists a locally-written repo's LtHash state and rev as its
// head, and its digest and rev as its writer row.
func saveRepoHash(
	tx *gorm.DB,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
	h spacecommit.LtHash,
	rev syntax.TID,
	spaceRev syntax.TID,
) error {
	if err := tx.Save(&spaceRepoHead{
		SpaceRef: habitat_syntax.ToModel(space),
		Repo:     repo,
		Hash:     h.State(),
		Rev:      rev,
	}).Error; err != nil {
		return err
	}
	return saveWriter(tx, space, repo, h.Sum(), rev, spaceRev)
}

// RepoSnapshot returns a repo's head commit together with its record
// blocks, read as of the same point: on Postgres both reads happen inside
// the same advisory-locked transaction every write uses, so a
// concurrent write cannot land between them, and the commit is built from
// that same frozen rev/hash. commit is nil when the repo has never been
// written in the space; a cleared repo has a commit and no blocks.
func (s *Store) RepoSnapshot(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
) (commit *spacecommit.Commit, blocks []RecordBlock, err error) {
	ctx, span := tracer.Start(ctx, "spaces.RepoSnapshot", trace.WithAttributes(
		telemetry.Space(uri),
		telemetry.Repo(repo),
	))
	defer func() { telemetry.End(span, err) }()
	var revision string
	var hash []byte
	// A repo kept here in a space hosted elsewhere is read like any other.
	hosted, err := s.CheckSpaceExists(ctx, uri)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get space: %w", err)
	} else if !hosted {
		if _, err := s.spaceHostedElsewhere(ctx, uri); err != nil {
			return nil, nil, err
		}
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, uri, repo); err != nil {
			return err
		}

		h, rev, ok, err := loadRepoHash(tx, uri, repo)
		if err != nil {
			return fmt.Errorf("repo head: %w", err)
		}
		if !ok {
			return nil
		}
		revision, hash = rev.String(), h.Sum()

		var rows []spaceRecord
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Where("repo = ?", repo).
			Order("collection ASC, rkey ASC").
			Find(&rows).Error; err != nil {
			return err
		}
		blocks = make([]RecordBlock, len(rows))
		for i, row := range rows {
			raw, err := row.cbor()
			if err != nil {
				return fmt.Errorf("record %s/%s: %w", row.Collection, row.Rkey, err)
			}
			blocks[i] = RecordBlock{
				Collection: row.Collection,
				Rkey:       row.Rkey,
				Cid:        cid.MustParse(row.Cid),
				Bytes:      raw,
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if revision == "" {
		return nil, nil, nil
	}
	commit = new(spacecommit.New(uri, repo, revision, hash))
	return commit, blocks, nil
}

// ListRepoOps returns a repo's operations within a space after a given
// revision, ordered by revision ascending, for incremental sync. commit is
// the repo's current commit, returned with every page as the proposal
// requires. The head is read inside the same locked transaction as the
// ops, so on the last page (fewer than limit ops) it is the commit over
// exactly the state these ops leave the caller at, never a write that
// landed between the two reads. commit is nil when the repo has never
// been written.
func (s *Store) ListRepoOps(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	since string,
	limit int,
) (records []Record, commit *spacecommit.Commit, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ListRepoOps", trace.WithAttributes(
		telemetry.Space(uri),
		telemetry.Repo(repo),
		attribute.String("habitat.since", since),
		attribute.Int("habitat.limit", limit),
	))
	defer func() { telemetry.End(span, err) }()
	if limit <= 0 {
		limit = 100
	}
	var headRev syntax.TID
	var headHash []byte
	var headFound bool
	var rows []spaceRecord
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, uri, repo); err != nil {
			return err
		}

		h, rev, found, err := loadRepoHash(tx, uri, repo)
		if err != nil {
			return fmt.Errorf("repo head: %w", err)
		}
		headRev, headHash, headFound = rev, h.Sum(), found
		if since != "" && found && since > string(rev) {
			return ErrRevTooFar
		}

		query := tx.Unscoped().
			Model(&spaceRecord{}).
			Scopes(habitat_syntax.InSpace(uri)).
			Where("repo = ?", repo)
		if since != "" {
			query = query.Where("rev > ?", since)
		}
		return query.Order("rev ASC").Limit(limit).Find(&rows).Error
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list repo ops: %w", err)
	}
	span.SetAttributes(
		attribute.Int("habitat.ops", len(rows)),
		attribute.String("habitat.head_rev", headRev.String()),
	)

	records = make([]Record, len(rows))
	for i, row := range rows {
		value, err := row.decode()
		if err != nil {
			return nil, nil, err
		}
		if row.DeletedAt.Valid {
			records[i] = Record{
				Owner:      row.Repo,
				Collection: row.Collection,
				Rkey:       row.Rkey,
				Rev:        string(row.Rev),
				Prev:       row.PrevCid,
				UpdatedAt:  row.DeletedAt.Time,
				// empty cid and value
			}
		} else {
			records[i] = Record{
				Owner:      row.Repo,
				Collection: row.Collection,
				Rkey:       row.Rkey,
				Value:      value,
				Rev:        string(row.Rev),
				Prev:       row.PrevCid,
				UpdatedAt:  row.UpdatedAt,
				Cid:        cid.MustParse(row.Cid),
			}
		}
	}
	if headFound {
		commit = new(spacecommit.New(uri, repo, headRev.String(), headHash))
	}
	return records, commit, nil
}

// ListRepoHeads returns the latest oplog revision of every repo with local
// records, across all spaces, read from the oplog: a deletion counts as
// a revision, so a repo whose records were all deleted is still listed at
// the revision of its last deletion. Consumers of [Store.ListRepoOps]
// compare it with their own cursor to find repos they are behind on.
func (s *Store) ListRepoHeads(ctx context.Context) (_ []RepoHead, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ListRepoHeads")
	defer func() { telemetry.End(span, err) }()
	var rows []struct {
		habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
		Repo                         syntax.DID
		Rev                          syntax.TID
	}
	// Unscoped, so deleted records' tombstones count towards the head.
	if err := s.db.WithContext(ctx).Unscoped().Model(&spaceRecord{}).
		Select("space_owner, space_type, space_skey, repo, MAX(rev) AS rev").
		Group("space_owner, space_type, space_skey, repo").
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("list repo heads: %w", err)
	}
	heads := make([]RepoHead, len(rows))
	for i, row := range rows {
		heads[i] = RepoHead{Space: row.URI(), Repo: row.Repo, Rev: row.Rev}
	}
	span.SetAttributes(attribute.Int("habitat.repos", len(heads)))
	return heads, nil
}

// RepoHeadCommit returns the commit over a repo's current head
// state. commit is nil when the repo has never been written in the space.
func (s *Store) RepoHeadCommit(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
) (commit *spacecommit.Commit, err error) {
	rev, hash, found, err := s.RepoHead(ctx, uri, repo)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return new(spacecommit.New(uri, repo, rev, hash)), nil
}
