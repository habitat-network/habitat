package spaces

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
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
	var rows []spaceRecord
	if err := tx.
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ?", repo).
		Select("collection", "rkey", "cid").
		Find(&rows).Error; err != nil {
		return spacecommit.LtHash{}, "", fmt.Errorf("rebuild repo hash: %w", err)
	}
	for _, row := range rows {
		h.Add(spacecommit.RecordElement(row.Collection, row.Rkey, row.Cid))
	}
	// The repo's last op, a delete included, is the rev to pass.
	var last []syntax.TID
	if err := tx.Model(&spaceOp{}).
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ?", repo).
		Order("rev DESC").Limit(1).
		Pluck("rev", &last).Error; err != nil {
		return spacecommit.LtHash{}, "", fmt.Errorf("rebuild repo head: %w", err)
	}
	if len(last) > 0 {
		head = last[0]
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

// spaceOp is one operation of a repo's log: a record created, updated or
// deleted. The log is append-only. The ops of one batch share its Rev and are
// ordered by Idx, so (Rev, Idx) orders a repo's whole log and is what
// [Store.ListRepoOps] pages by.
//
// An op holds no value: the record's current value is in [spaceRecord], and
// the value of a version since replaced is not kept.
type spaceOp struct {
	// SpaceRef holds the parts of Space and is the key
	SpaceRef habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo     syntax.DID                   `gorm:"primaryKey"`
	Rev      syntax.TID                   `gorm:"primaryKey"`
	// Idx is the op's position in its batch, from 0.
	Idx        int `gorm:"primaryKey;autoIncrement:false"`
	Collection syntax.NSID
	Rkey       syntax.RecordKey
	// Cid is the record's CID after the op, empty for a delete.
	Cid string
	// Prev is the record's CID before the op, empty for a create.
	Prev      string
	CreatedAt time.Time
}

// Op is one operation of a repo's log, as [Store.ListRepoOps] returns it.
type Op struct {
	// Rev is the revision of the batch the op was applied in, and Idx its
	// position in that batch.
	Rev        syntax.TID
	Idx        int
	Collection syntax.NSID
	Rkey       syntax.RecordKey
	// Cid is the record's CID after the op, undefined for a delete.
	Cid cid.Cid
	// Prev is the record's CID before the op, undefined for a create.
	Prev cid.Cid
	// Value is the record the op wrote. It is nil for a delete, and for a
	// write whose record has changed since: the log keeps what happened, not
	// every version, and a later op carries the record's current value.
	Value map[string]any
	// Time is when the op was applied.
	Time time.Time
}

// Deletes reports whether the op deleted its record.
func (o Op) Deletes() bool { return !o.Cid.Defined() }

// OpCursor is a position in a repo's log, after which [Store.ListRepoOps]
// lists. It is "<rev>", after every op of that revision, or "<rev>/<idx>",
// after one op of it, when a page ended inside a batch. The empty cursor is
// the start of the log.
type OpCursor string

// OpsAfter is the position after every op of rev, which is how a syncer that
// has applied a repo up to rev asks for what followed.
func OpsAfter(rev syntax.TID) OpCursor { return OpCursor(rev) }

// ParseOpCursor validates a cursor received from a caller. It returns
// [ErrInvalidCursor] for one [Store.ListRepoOps] could not have issued.
func ParseOpCursor(raw string) (OpCursor, error) {
	if raw == "" {
		return "", nil
	}
	rev, idx, partial := strings.Cut(raw, "/")
	if _, err := syntax.ParseTID(rev); err != nil {
		return "", ErrInvalidCursor
	}
	if partial {
		// Only the form opCursor writes: no sign, no leading zeros.
		n, err := strconv.Atoi(idx)
		if err != nil || n < 0 || strconv.Itoa(n) != idx {
			return "", ErrInvalidCursor
		}
	}
	return OpCursor(raw), nil
}

// opCursor is the position after op idx of rev.
func opCursor(rev syntax.TID, idx int) OpCursor {
	return OpCursor(rev.String() + "/" + strconv.Itoa(idx))
}

// parts splits the cursor. partial is false when it covers the whole rev.
func (c OpCursor) parts() (rev syntax.TID, idx int, partial bool) {
	r, i, partial := strings.Cut(string(c), "/")
	if partial {
		// A cursor that doesn't parse is rejected by ParseOpCursor; one made
		// here always does.
		idx, _ = strconv.Atoi(i)
	}
	return syntax.TID(r), idx, partial
}

// Covers reports whether a consumer at this cursor has every op up to and
// including those of rev, so it has nothing to fetch from a repo whose head
// is rev.
func (c OpCursor) Covers(rev syntax.TID) bool {
	at, _, partial := c.parts()
	return at > rev || (at == rev && !partial)
}

// OpsPage is one page of a repo's log.
type OpsPage struct {
	Ops []Op
	// Next is the position after the last op of the page, to pass back for
	// the page after it. It is empty when the page is.
	Next OpCursor
	// Commit is the repo's current commit, or nil when the repo has never
	// been written.
	Commit *spacecommit.Commit
}

// ListRepoOps returns a page of a repo's operations within a space after a
// position in its log, oldest first, for incremental sync. A page of fewer
// than limit ops is the last. The page's commit is the repo's current
// commit, returned with every page as the proposal requires. The head is
// read inside the same locked transaction as the ops, so on the last page it
// is the commit over exactly the state these ops leave the caller at, never
// a write that landed between the two reads.
//
// A position past the repo's head is [ErrRevTooFar].
func (s *Store) ListRepoOps(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	after OpCursor,
	limit int,
) (_ OpsPage, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ListRepoOps", trace.WithAttributes(
		telemetry.Space(uri),
		telemetry.Repo(repo),
		attribute.String("habitat.since", string(after)),
		attribute.Int("habitat.limit", limit),
	))
	defer func() { telemetry.End(span, err) }()
	if limit <= 0 {
		limit = 100
	}
	afterRev, afterIdx, partial := after.parts()
	var headRev syntax.TID
	var headHash []byte
	var headFound bool
	var rows []spaceOp
	current := map[recordKey]spaceRecord{}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, uri, repo); err != nil {
			return err
		}

		h, rev, found, err := loadRepoHash(tx, uri, repo)
		if err != nil {
			return fmt.Errorf("repo head: %w", err)
		}
		headRev, headHash, headFound = rev, h.Sum(), found
		if found && afterRev > rev {
			return ErrRevTooFar
		}

		query := tx.Scopes(habitat_syntax.InSpace(uri)).Where("repo = ?", repo)
		switch {
		case partial:
			query = query.Where("rev > ? OR (rev = ? AND idx > ?)", afterRev, afterRev, afterIdx)
		case afterRev != "":
			query = query.Where("rev > ?", afterRev)
		}
		// One more than the page, to tell whether it ends inside a batch.
		if err := query.Order("rev ASC, idx ASC").Limit(limit + 1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		// The records the page's ops wrote, as they are now, for the values.
		var keys [][]any
		for _, row := range rows[:min(limit, len(rows))] {
			if row.Cid != "" {
				keys = append(keys, []any{row.Collection, row.Rkey})
			}
		}
		if len(keys) == 0 {
			return nil
		}
		var records []spaceRecord
		if err := tx.Scopes(habitat_syntax.InSpace(uri)).
			Where("repo = ? AND (collection, rkey) IN ?", repo, keys).
			Find(&records).Error; err != nil {
			return err
		}
		for _, r := range records {
			current[recordKey{r.Collection, r.Rkey}] = r
		}
		return nil
	})
	if err != nil {
		return OpsPage{}, fmt.Errorf("list repo ops: %w", err)
	}

	var page OpsPage
	if headFound {
		page.Commit = new(spacecommit.New(uri, repo, headRev.String(), headHash))
	}
	// The rev of the op after the page, if there is one: when it is the last
	// op's rev too, the page ends inside a batch.
	var following syntax.TID
	if len(rows) > limit {
		following = rows[limit].Rev
		rows = rows[:limit]
	}
	span.SetAttributes(
		attribute.Int("habitat.ops", len(rows)),
		attribute.String("habitat.head_rev", headRev.String()),
	)
	if len(rows) == 0 {
		return page, nil
	}
	page.Ops = make([]Op, len(rows))
	for i, row := range rows {
		op := Op{
			Rev:        row.Rev,
			Idx:        row.Idx,
			Collection: row.Collection,
			Rkey:       row.Rkey,
			Time:       row.CreatedAt,
		}
		if op.Cid, err = parseOptionalCid(row.Cid); err != nil {
			return OpsPage{}, fmt.Errorf("op %s/%d cid: %w", row.Rev, row.Idx, err)
		}
		if op.Prev, err = parseOptionalCid(row.Prev); err != nil {
			return OpsPage{}, fmt.Errorf("op %s/%d prev: %w", row.Rev, row.Idx, err)
		}
		// Only the version the record still holds has a value to give.
		if r, ok := current[recordKey{row.Collection, row.Rkey}]; ok && r.Cid == row.Cid {
			if op.Value, err = r.decode(); err != nil {
				return OpsPage{}, fmt.Errorf("op %s/%d value: %w", row.Rev, row.Idx, err)
			}
		}
		page.Ops[i] = op
	}
	last := rows[len(rows)-1]
	page.Next = OpsAfter(last.Rev)
	if following == last.Rev {
		page.Next = opCursor(last.Rev, last.Idx)
	}
	return page, nil
}

// recordKey names a record within a repo.
type recordKey struct {
	collection syntax.NSID
	rkey       syntax.RecordKey
}

// parseOptionalCid parses a stored CID, where the empty string is none.
func parseOptionalCid(raw string) (cid.Cid, error) {
	if raw == "" {
		return cid.Undef, nil
	}
	return cid.Parse(raw)
}

// ListRepoHeads returns the latest oplog revision of every repo with local
// records, across all spaces, read from the oplog: a deletion counts as
// a revision, so a repo whose records were all deleted is still listed at
// the revision of its last deletion. Consumers of [Store.ListRepoOps]
// compare it with their own cursor (see [OpCursor.Covers]) to find repos
// they are behind on.
func (s *Store) ListRepoHeads(ctx context.Context) (_ []RepoHead, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ListRepoHeads")
	defer func() { telemetry.End(span, err) }()
	var rows []struct {
		habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
		Repo                         syntax.DID
		Rev                          syntax.TID
	}
	if err := s.db.WithContext(ctx).Model(&spaceOp{}).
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
