package spaces

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/datatypes"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/internal/spacecommit"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

var tracer = otel.Tracer("spaces/store")

// GORM models
type space struct {
	Owner syntax.DID              `gorm:"primaryKey"`
	Type  syntax.NSID             `gorm:"primaryKey"`
	Skey  habitat_syntax.SpaceKey `gorm:"primaryKey"`
	// Rev is the space's own revision (TID), advanced to a fresh TID on every
	// write to any of its repos. Syncers use it to detect missed
	// notifications and to catch up via listRepos's since.
	Rev syntax.TID
	// Policy is the JSON-encoded space policy. Every space has one.
	Policy    datatypes.JSON
	CreatedAt time.Time
}

// deletedSpace is a deleted space's tombstone. It outlives the space so that
// authorizeSpaceSync keeps answering SpaceDeleted to syncers that missed the
// notifySpaceDeleted, and so pending notifySpaceDeleted retries can tell a
// space that is still deleted from one recreated since. Recreating the space
// removes it.
type deletedSpace struct {
	Owner     syntax.DID              `gorm:"primaryKey"`
	Type      syntax.NSID             `gorm:"primaryKey"`
	Skey      habitat_syntax.SpaceKey `gorm:"primaryKey"`
	DeletedAt time.Time
	// Seq is the deletion's position in the event log; 0 until
	// [Store.SequenceEvents] gives it one.
	Seq EventSeq `gorm:"not null;default:0;index"`
}

type spaceRecord struct {
	// SpaceRef holds the parts of Space and is the key
	SpaceRef   habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo       syntax.DID                   `gorm:"primaryKey"`
	Collection syntax.NSID                  `gorm:"primaryKey"`
	Rkey       syntax.RecordKey             `gorm:"primaryKey"`
	// ValueJSON is the record as JSON in the database's native JSON type. The
	// record's DAG-CBOR block is rebuilt from it when needed (see cbor).
	ValueJSON datatypes.JSON
	Rev       syntax.TID `gorm:"uniqueIndex"`
	Cid       string
	PrevCid   string // cid of the record's prior version, for the oplog
	// Seq is the record's latest write's position in the event log. Every
	// write resets it to 0, pending, and [Store.SequenceEvents] gives it the
	// next seq once the write has committed.
	Seq       EventSeq `gorm:"not null;default:0;index"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt
}

// blobRef tracks which record within a space references a blob CID.
// getBlob uses it to authorize a request: a cid is readable if it is
// referenced by some record in the space the caller can already read.
// The write path (applyWrites) keeps it in sync by clearing a record's prior
// refs and re-inserting the ones extracted from its new value on every write.
type blobRef struct {
	Cid string `gorm:"primaryKey"`
	// SpaceRef holds the parts of Space and is the key
	SpaceRef   habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo       syntax.DID                   `gorm:"primaryKey"`
	Collection syntax.NSID                  `gorm:"primaryKey"`
	Rkey       syntax.RecordKey             `gorm:"primaryKey"`
}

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

// RepoHead is a repo's latest oplog revision within a space. See
// [Store.ListRepoHeads].
type RepoHead struct {
	Space habitat_syntax.SpaceURI
	Repo  syntax.DID
	Rev   syntax.TID
}

// Record is a single record within a space
type Record struct {
	// Space is only populated by methods that can return records from more
	// than one space in a single call (e.g. GetRecords); it's the zero value
	// elsewhere, since the caller already supplies the space in that case.
	Space      habitat_syntax.SpaceURI
	Owner      syntax.DID
	Collection syntax.NSID
	Rkey       syntax.RecordKey
	Value      map[string]any
	Rev        string
	Prev       string
	Cid        cid.Cid
	UpdatedAt  time.Time
}

// LocalIdentities answers whether an identity is hosted by this server, which
// is how the store tells a space it would host from one hosted elsewhere. Hive
// satisfies it: LookupDID returns [identity.ErrDIDNotFound] for an account
// that isn't one of its own.
type LocalIdentities interface {
	LookupDID(ctx context.Context, did syntax.DID) (*identity.Identity, error)
}

// WriteAction is the kind of operation a [Write] performs.
type WriteAction string

const (
	WriteCreate WriteAction = "create"
	WriteUpdate WriteAction = "update"
	WriteDelete WriteAction = "delete"
	// WritePut creates the record, or updates it if it exists. Which one is
	// decided inside the batch's transaction, against the record as the
	// writes before it in the batch left it, so a put never races another
	// writer the way reading first and then choosing would.
	WritePut WriteAction = "put"
)

// Write is a single operation in an [Store.ApplyWrites] batch. Rkey may be
// empty only for WriteCreate and WritePut, in which case one is generated (and
// a put creates). Value is unused by WriteDelete.
type Write struct {
	Action     WriteAction
	Collection syntax.NSID
	Rkey       syntax.RecordKey
	Value      MarshaledRecord
	// SwapCID, if set, requires the current record to have this CID.
	SwapCID string
}

// WriteResult is the outcome of one [Write]. Cid is nil for WriteDelete.
type WriteResult struct {
	URI habitat_syntax.SpaceRecordURI
	Cid *cid.Cid
}

// Notifier is notified when a space changes so it can deliver events to
// registered syncers. Implementations must be non-blocking and best-effort.
type Notifier interface {
	// NotifyWrite reports that a repo advanced to a new revision within a space.
	// spaceRev is the space's revision after the write and prevSpaceRev its
	// revision before it, so a receiver can detect a gap in the sequence.
	NotifyWrite(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		rev syntax.TID,
		hash []byte,
		spaceRev syntax.TID,
		prevSpaceRev syntax.TID,
	)
	// NotifyWriterRemoved reports that a repo was removed from a space's writer
	// set, at spaceRev (after prevSpaceRev).
	NotifyWriterRemoved(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		spaceRev syntax.TID,
		prevSpaceRev syntax.TID,
	)
	// NotifySpaceDeleted reports that a space was deleted.
	NotifySpaceDeleted(ctx context.Context, space habitat_syntax.SpaceURI)
}

// Notifiers is a [Notifier] that passes each notification to every notifier in
// it, in order.
type Notifiers []Notifier

// NotifyWrite implements [Notifier].
func (n Notifiers) NotifyWrite(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	rev syntax.TID,
	hash []byte,
	spaceRev syntax.TID,
	prevSpaceRev syntax.TID,
) {
	for _, notifier := range n {
		notifier.NotifyWrite(ctx, space, repo, rev, hash, spaceRev, prevSpaceRev)
	}
}

// NotifyWriterRemoved implements [Notifier].
func (n Notifiers) NotifyWriterRemoved(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	spaceRev syntax.TID,
	prevSpaceRev syntax.TID,
) {
	for _, notifier := range n {
		notifier.NotifyWriterRemoved(ctx, space, repo, spaceRev, prevSpaceRev)
	}
}

// NotifySpaceDeleted implements [Notifier].
func (n Notifiers) NotifySpaceDeleted(ctx context.Context, space habitat_syntax.SpaceURI) {
	for _, notifier := range n {
		notifier.NotifySpaceDeleted(ctx, space)
	}
}

var (
	ErrSpaceNotFound       = errors.New("space not found")
	ErrSpaceAlreadyExists  = errors.New("space already exists")
	ErrRecordNotFound      = errors.New("record not found")
	ErrRecordAlreadyExists = errors.New("record already exists")
	ErrRecordChanged       = errors.New("record does not match the expected CID")
	ErrUserAlreadyMember   = errors.New("user is already a member of the space")
	ErrNotAMember          = errors.New("user is not a member of the space")
	ErrCannotRemoveOrg     = errors.New("cannot remove the org from the space")
	ErrRepoNotFound        = errors.New("repo not found")
	ErrRevTooFar           = errors.New("since revision is ahead of the repo head")
	ErrRecordTooLarge      = errors.New("record too large")
	ErrInvalidRecord       = errors.New("record does not conform to atproto data model")
)

// ---- Store implementation ----

// Store persists spaces, their repos and records, and the event log over
// them. Consumers depend on the few methods they call through interfaces
// they declare themselves.
type Store struct {
	db          *gorm.DB
	clock       *syntax.TIDClock
	notifier    Notifier
	local       LocalIdentities
	repoUpdates RepoUpdateQueue
	remoteSyncs RemoteSyncQueue
}

// NewStore creates a spaces store. notifier may be nil to disable notifyWrite
// delivery. local says which accounts this server hosts: a write to a space
// this store holds no row for is kept here only when the space's authority is
// hosted elsewhere, and repoUpdates then announces it to the authority. It may
// be nil to announce nothing. remoteSyncs fetches the records of external
// writers whose PDS reports a write; nil fetches nothing.
func NewStore(
	db *gorm.DB,
	notifier Notifier,
	local LocalIdentities,
	repoUpdates RepoUpdateQueue,
	remoteSyncs RemoteSyncQueue,
) *Store {
	if notifier == nil {
		notifier = Notifiers(nil)
	}
	if repoUpdates == nil {
		repoUpdates = noRepoUpdates{}
	}
	if remoteSyncs == nil {
		remoteSyncs = noRemoteSyncs{}
	}
	return &Store{
		db:          db,
		clock:       syntax.NewTIDClock(0),
		notifier:    notifier,
		local:       local,
		repoUpdates: repoUpdates,
		remoteSyncs: remoteSyncs,
	}
}

// WithTx returns a copy of the store scoped to the given transaction, so its
// DB writes participate in a caller-managed transaction.
func (s *Store) WithTx(tx *gorm.DB) *Store {
	return &Store{
		db:          tx,
		clock:       s.clock,
		notifier:    s.notifier,
		local:       s.local,
		repoUpdates: s.repoUpdates,
		remoteSyncs: s.remoteSyncs,
	}
}

// CreateSpace creates a space governed by policy, which every space must
// have. A policy that doesn't validate returns ErrInvalidPolicy, and a
// group policy, which must be published as well, ErrUnsupportedPolicy.
func (s *Store) CreateSpace(
	ctx context.Context,
	authority syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy Policy,
) (_ habitat_syntax.SpaceURI, err error) {
	ctx, span := tracer.Start(ctx, "spaces.CreateSpace", trace.WithAttributes(
		attribute.String("habitat.space.owner", authority.String()),
		attribute.String("habitat.space.type", spaceType.String()),
	))
	defer func() { telemetry.End(span, err) }()
	rawPolicy, err := encodeSpacePolicy(policy)
	if err != nil {
		return "", err
	}
	if skey == "" {
		// TODO: should this / does this need to be a TID?
		skey = habitat_syntax.NewSkey(s.clock.Next())
	}

	uri := habitat_syntax.ConstructSpaceURI(authority, spaceType, skey)
	span.SetAttributes(telemetry.Space(uri))
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&space{
			Owner:  authority,
			Type:   spaceType,
			Skey:   skey,
			Policy: rawPolicy,
		}).Error; err != nil {
			return err
		}
		// Recreating a deleted space makes it a new space: it no longer
		// answers SpaceDeleted, and pending deletion notices for the old one
		// stop rather than purge syncers' copies of this one.
		return tx.
			Where("owner = ? AND type = ? AND skey = ?", authority, spaceType, skey).
			Delete(&deletedSpace{}).Error
	})
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return "", ErrSpaceAlreadyExists
	} else if err != nil {
		return "", err
	}

	return uri, nil
}

// ListSpaces returns the URIs of the spaces `member` holds a permissioned
// repo in — the spaces it has written at least one record to — most
// recently written first. A space `member` owns but has never written to is
// not listed, and neither is one whose records it has since deleted.
func (s *Store) ListSpaces(
	ctx context.Context,
	member syntax.DID,
	filterOwner *syntax.DID,
	filterType *syntax.NSID,
) ([]habitat_syntax.SpaceURI, error) {
	// The writer set is the whole answer: spaceRepo holds one row per repo a
	// member has written into a space, keyed by the space URI, so the URIs are
	// read straight out of it. The spaces table is not consulted, which means a
	// space nobody has written to is not listed at all.
	//
	// An emptied repo keeps its row, so it stays in the writer set and answers
	// sync with the empty commit, but an empty repo and a nonexistent one are
	// equivalent (0016, "Repo lifecycle"): a member holds a repo in a space
	// only while it has records there. A remote writer's records live on the
	// repo's own host, so it is listed as written.
	query := s.db.WithContext(ctx).
		Model(&spaceRepo{}).
		Where("repo = ?", member).
		Where(remoteWriter("space_repos") + ` OR EXISTS (
			SELECT 1 FROM space_records r
			WHERE r.space_owner = space_repos.space_owner
				AND r.space_type = space_repos.space_type
				AND r.space_skey = space_repos.space_skey
				AND r.repo = space_repos.repo
				AND r.deleted_at IS NULL
		)`)
	if filterOwner != nil || filterType != nil {
		if filterOwner != nil {
			query = query.Where("space_owner = ?", *filterOwner)
		}
		if filterType != nil {
			query = query.Where("space_type = ?", *filterType)
		}
	}

	var rows []spaceRepo
	if err := query.Order("updated_at DESC").
		Select("space_owner", "space_type", "space_skey").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list written spaces: %w", err)
	}
	uris := make([]habitat_syntax.SpaceURI, len(rows))
	for i, row := range rows {
		uris[i] = row.SpaceRef.URI()
	}
	return uris, nil
}

// CheckSpaceExists implements [Store].
func (s *Store) CheckSpaceExists(
	ctx context.Context,
	uri habitat_syntax.SpaceString,
) (bool, error) {
	var sp space
	err := s.db.WithContext(ctx).
		Where("owner = ?", uri.SpaceAuthority()).
		Where("type = ?", uri.SpaceType()).
		Where("skey = ?", uri.SpaceKey()).
		First(&sp).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	return true, nil
}

// spaceHostedElsewhere reports whether a space this store has no row for is
// one whose authority is another host, so that repos in it can be kept and
// read here. A space whose authority is hosted here must exist: it is
// ErrSpaceNotFound otherwise.
func (s *Store) spaceHostedElsewhere(
	ctx context.Context,
	uri habitat_syntax.SpaceString,
) (bool, error) {
	if _, err := s.local.LookupDID(ctx, uri.SpaceAuthority()); err == nil {
		return false, ErrSpaceNotFound
	} else if !errors.Is(err, identity.ErrDIDNotFound) {
		return false, fmt.Errorf("look up space authority: %w", err)
	}
	return true, nil
}

// SpaceRev returns the space's current revision, or ErrSpaceNotFound.
func (s *Store) SpaceRev(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
) (syntax.TID, error) {
	var sp space
	err := s.db.WithContext(ctx).
		Where("owner = ? AND type = ? AND skey = ?", uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey()).
		First(&sp).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", ErrSpaceNotFound
	} else if err != nil {
		return "", fmt.Errorf("get space rev: %w", err)
	}
	return sp.Rev, nil
}

// IsSpaceDeleted reports whether the space was deleted and hasn't been
// recreated since. A space that never existed is not deleted.
func (s *Store) IsSpaceDeleted(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error) {
	var count int64
	err := s.db.WithContext(ctx).
		Model(&deletedSpace{}).
		Where("owner = ? AND type = ? AND skey = ?", uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey()).
		Count(&count).Error
	if err != nil {
		return false, fmt.Errorf("check space deleted: %w", err)
	}
	return count > 0, nil
}

// likeEscaper escapes the LIKE wildcards in a value interpolated into a
// pattern, for use with "ESCAPE '\'". A DID can legitimately carry both: a
// did:web holding a port percent-encodes it (did:web:example.com%3A8080), and %
// would otherwise match anything.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeLike(s string) string {
	return likeEscaper.Replace(s)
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

// advanceSpaceRev moves the space's revision to a fresh TID inside tx and
// returns the previous and new revisions. The space row is locked for the
// update so concurrent writes to different repos in the space are sequenced:
// each sees the revision the one before it produced as its previous revision.
func (s *Store) advanceSpaceRev(
	tx *gorm.DB,
	uri habitat_syntax.SpaceString,
) (syntax.TID, syntax.TID, error) {
	var sp space
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("owner = ? AND type = ? AND skey = ?",
			uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey()).
		First(&sp).Error; err != nil {
		return "", "", fmt.Errorf("lock space: %w", err)
	}
	// Past the stored revision even when it was minted by an instance whose
	// clock runs ahead of this one's.
	cur := revAfter(s.clock, sp.Rev)
	if err := tx.Model(&space{}).
		Where("owner = ? AND type = ? AND skey = ?",
			uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey()).
		Update("rev", cur).Error; err != nil {
		return "", "", fmt.Errorf("advance space rev: %w", err)
	}
	return sp.Rev, cur, nil
}

// lockRepo acquires the per-repo advisory lock applyWrites holds for a whole
// write, so a read inside the same transaction cannot race a
// concurrent writer: it blocks until an in-flight write finishes and holds the
// lock until the read commits. It is a no-op outside Postgres, where SQLite
// serializes whole transactions already.
func lockRepo(tx *gorm.DB, space habitat_syntax.SpaceString, repo syntax.DID) error {
	if tx.Name() != "postgres" {
		return nil
	}
	if err := tx.Exec(
		`SELECT pg_advisory_xact_lock(hashtext(?), hashtext(?))`,
		// The legacy form keeps the key stable across server versions that
		// overlap during a deploy: older ones hash the at:// URI.
		habitat_syntax.ConstructSpaceURI(
			space.SpaceAuthority(), space.SpaceType(), space.SpaceKey()).Legacy(),
		repo,
	).Error; err != nil {
		return fmt.Errorf("failed to acquire lock: %w", err)
	}
	return nil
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
	var prevSpaceRev, spaceRev syntax.TID
	removed := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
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
		prevSpaceRev, spaceRev, err = s.advanceSpaceRev(tx, uri)
		if err != nil {
			return err
		}
		removed = true
		return tx.Model(&spaceRepo{}).
			Scopes(habitat_syntax.InSpace(uri)).Where("repo = ?", repo).
			Updates(map[string]any{"removed": true, "space_rev": spaceRev}).Error
	})
	if err != nil {
		return err
	}
	if removed {
		// Best-effort: tell registered syncers, as a write does.
		s.notifier.NotifyWriterRemoved(ctx, uri, repo, spaceRev, prevSpaceRev)
	}
	return nil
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
		Where("owner = ? AND type = ? AND skey = ?",
			uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey()).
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

	var prevSpaceRev, spaceRev syntax.TID
	stale := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, uri, repo); err != nil {
			return err
		}
		// Revs are TIDs, which sort lexically in time order. A notification
		// at or behind the repo's tracked rev is late or replayed: ignore it
		// rather than roll the repo back, per the spaces proposal.
		var current spaceRepo
		err := tx.Scopes(habitat_syntax.InSpace(uri)).Where("repo = ?", repo).First(&current).Error
		if err == nil && current.Rev >= rev {
			stale = true
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("load repo: %w", err)
		} else {
			prevSpaceRev, spaceRev, err = s.advanceSpaceRev(tx, uri)
			if err != nil {
				return err
			}
			if err := saveWriter(tx, uri, repo, hash, rev, spaceRev); err != nil {
				return err
			}
		}
		if err := s.remoteSyncs.QueueRemoteSync(ctx, tx, uri, repo); err != nil {
			return fmt.Errorf("queue remote sync: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("register remote write: %w", err)
	}
	if stale {
		return nil
	}

	// Best-effort: forward to registered syncers, same as a local write.
	s.notifier.NotifyWrite(ctx, uri, repo, rev, hash, spaceRev, prevSpaceRev)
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
			if err := s.remoteSyncs.QueueRemoteSync(ctx, tx, uri, w.DID); err != nil {
				return fmt.Errorf("queue remote sync %s: %w", w.DID, err)
			}
			newest = max(newest, w.SpaceRev)
		}
		if newest == "" {
			return nil
		}
		// Revisions are TIDs, which sort in time order: only ever move up.
		return tx.Model(&space{}).
			Where("owner = ? AND type = ? AND skey = ? AND rev < ?",
				uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey(), newest).
			Update("rev", newest).Error
	})
}

// ---- Record operations ----

// PutRecord creates or replaces one record, as a [WritePut] batch of
// [Store.ApplyWrites]; an empty rkey gets a generated TID. It takes the
// record value as a [MarshaledRecord] — callers must validate and marshal
// user input via [MarshalRecord] before calling PutRecord.
func (s *Store) PutRecord(
	ctx context.Context,
	spaceRef habitat_syntax.SpaceString,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	value MarshaledRecord,
) (habitat_syntax.SpaceRecordURI, *cid.Cid, error) {
	space := habitat_syntax.ConstructSpaceURI(
		spaceRef.SpaceAuthority(), spaceRef.SpaceType(), spaceRef.SpaceKey())
	results, err := s.applyWrites(ctx, "spaces.PutRecord", space, repo, batch(Write{
		Action: WritePut, Collection: collection, Rkey: rkey, Value: value,
	}))
	if err != nil {
		return "", nil, err
	}
	return results[0].URI, results[0].Cid, nil
}

func (s *Store) GetRecord(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
) (_ *Record, err error) {
	ctx, span := tracer.Start(ctx, "spaces.GetRecord", trace.WithAttributes(
		telemetry.Record(habitat_syntax.ConstructSpaceRecordURI(uri, repo, collection, rkey))...,
	))
	defer func() {
		if errors.Is(err, ErrRecordNotFound) {
			span.End()
			return
		}
		telemetry.End(span, err)
	}()
	var row spaceRecord
	err = s.db.WithContext(ctx).
		Scopes(habitat_syntax.InSpace(uri)).
		Where("repo = ? AND collection = ? AND rkey = ?", repo, collection, rkey).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// A missing record is an expected outcome (e.g. putRecord checking
		// whether one exists), not a failure, so the span is not marked errored.
		span.SetAttributes(attribute.Bool("habitat.record.found", false))
		return nil, ErrRecordNotFound
	} else if err != nil {
		return nil, err
	}

	value, err := row.decode()
	if err != nil {
		return nil, err
	}

	return &Record{
		Collection: collection,
		Rkey:       row.Rkey,
		Value:      value,
		Rev:        string(row.Rev),
		UpdatedAt:  row.UpdatedAt,
		Cid:        cid.MustParse(row.Cid),
	}, nil
}

// GetRecords batch-fetches the records identified by uris, in one query.
// A uri with no matching record is simply absent from the result (not an
// error); the result order is not guaranteed to match uris. uris may span
// different spaces and collections, so each returned Record carries its
// Space.
func (s *Store) GetRecords(
	ctx context.Context,
	uris []habitat_syntax.SpaceRecordURI,
) (_ []Record, err error) {
	if len(uris) == 0 {
		return nil, nil
	}
	ctx, span := tracer.Start(ctx, "spaces.GetRecords", trace.WithAttributes(
		telemetry.RecordURIs(uris),
	))
	defer func() { telemetry.End(span, err) }()

	conds := make([]string, len(uris))
	args := make([]any, 0, len(uris)*6)
	for i, uri := range uris {
		ref := habitat_syntax.ToModel(uri.SpaceURI())
		conds[i] = "(space_owner = ? AND space_type = ? AND space_skey = ? AND repo = ? AND collection = ? AND rkey = ?)"
		args = append(args, ref.Owner, ref.Type, ref.Skey, uri.Repo(), uri.Collection(), uri.Rkey())
	}
	where := strings.Join(conds, " OR ")

	var rows []spaceRecord
	if err := s.db.WithContext(ctx).Where(where, args...).Find(&rows).Error; err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.Int("habitat.records.found", len(rows)))

	records := make([]Record, 0, len(rows))
	for _, row := range rows {
		value, err := row.decode()
		if err != nil {
			// A record that can no longer be decoded (e.g. written before
			// write-time validation existed) shouldn't take down the whole
			// batch; skip it and keep going.
			slog.WarnContext(
				ctx, "skipping undecodable record in batch get",
				"space", row.SpaceRef.URI(),
				"repo", row.Repo,
				"collection", row.Collection,
				"rkey", row.Rkey,
				"err", err,
			)
			continue
		}
		records = append(records, Record{
			Space:      row.SpaceRef.URI(),
			Owner:      row.Repo,
			Collection: row.Collection,
			Rkey:       row.Rkey,
			Value:      value,
			Rev:        string(row.Rev),
			UpdatedAt:  row.UpdatedAt,
			Cid:        cid.MustParse(row.Cid),
		})
	}
	return records, nil
}

func (s *Store) ListRecords(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection *syntax.NSID,
) (_ []Record, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ListRecords", trace.WithAttributes(
		telemetry.Space(uri),
		telemetry.Repo(repo),
	))
	defer func() { telemetry.End(span, err) }()
	if collection != nil {
		span.SetAttributes(telemetry.Collection(*collection))
	}
	query := s.db.WithContext(ctx).
		Scopes(habitat_syntax.InSpace(uri)).
		Where("repo = ?", repo)

	if collection != nil {
		query = query.Where("collection = ?", collection)
	}

	var rows []spaceRecord
	if err := query.Order("rkey ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.Int("habitat.records.found", len(rows)))

	records := make([]Record, 0, len(rows))
	for _, row := range rows {
		value, err := row.decode()
		if err != nil {
			// A record that can no longer be decoded (e.g. written before
			// write-time validation existed) shouldn't take down the whole
			// listing; skip it and keep going.
			slog.WarnContext(
				ctx, "skipping undecodable record in list",
				"space", uri,
				"repo", repo,
				"collection", row.Collection,
				"rkey", row.Rkey,
				"err", err,
			)
			continue
		}
		records = append(records, Record{
			Owner:      row.Repo,
			Collection: row.Collection,
			Rkey:       row.Rkey,
			Value:      value,
			Rev:        string(row.Rev),
			UpdatedAt:  row.UpdatedAt,
			Cid:        cid.MustParse(row.Cid),
		})
	}

	return records, nil
}

// ErrInvalidCursor is returned by [Store.ListRecordsPage] for a cursor it
// did not issue.
var ErrInvalidCursor = errors.New("invalid cursor")

// DefaultListLimit and MaxListLimit bound a page of [Store.ListRecordsPage],
// matching the com.atproto.space.listRecords lexicon.
const (
	DefaultListLimit = 50
	MaxListLimit     = 1000
)

// ListRecordsPage returns one page of a repo's records, ordered by
// (collection, rkey), or the reverse when reverse is set. cursor is empty for
// the first page, then the cursor of the previous page; the returned cursor is
// empty once there are no more records. limit is clamped to
// [1, MaxListLimit], and 0 means DefaultListLimit.
func (s *Store) ListRecordsPage(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection *syntax.NSID,
	limit int,
	cursor string,
	reverse bool,
) (_ []Record, next string, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ListRecordsPage", trace.WithAttributes(
		telemetry.Space(uri),
		telemetry.Repo(repo),
	))
	defer func() { telemetry.End(span, err) }()
	if limit <= 0 {
		limit = DefaultListLimit
	}
	limit = min(limit, MaxListLimit)

	query := s.db.WithContext(ctx).
		Scopes(habitat_syntax.InSpace(uri)).
		Where("repo = ?", repo)
	if collection != nil {
		span.SetAttributes(telemetry.Collection(*collection))
		query = query.Where("collection = ?", collection)
	}
	cmp, dir := ">", "ASC"
	if reverse {
		cmp, dir = "<", "DESC"
	}
	if cursor != "" {
		raw, decErr := base64.RawURLEncoding.DecodeString(cursor)
		curColl, curRkey, ok := strings.Cut(string(raw), "\x00")
		if decErr != nil || !ok {
			return nil, "", ErrInvalidCursor
		}
		query = query.Where(
			"(collection "+cmp+" ?) OR (collection = ? AND rkey "+cmp+" ?)",
			curColl, curColl, curRkey,
		)
	}

	var rows []spaceRecord
	if err := query.
		Order("collection " + dir).Order("rkey " + dir).
		Limit(limit + 1).
		Find(&rows).Error; err != nil {
		return nil, "", err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = base64.RawURLEncoding.EncodeToString(
			[]byte(last.Collection.String() + "\x00" + last.Rkey.String()),
		)
	}
	span.SetAttributes(attribute.Int("habitat.records.found", len(rows)))

	records := make([]Record, 0, len(rows))
	for _, row := range rows {
		value, err := row.decode()
		if err != nil {
			slog.WarnContext(
				ctx, "skipping undecodable record in list",
				"space", uri,
				"repo", repo,
				"collection", row.Collection,
				"rkey", row.Rkey,
				"err", err,
			)
			continue
		}
		records = append(records, Record{
			Owner:      row.Repo,
			Collection: row.Collection,
			Rkey:       row.Rkey,
			Value:      value,
			Rev:        string(row.Rev),
			UpdatedAt:  row.UpdatedAt,
			Cid:        cid.MustParse(row.Cid),
		})
	}
	return records, next, nil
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

func (s *Store) DeleteSpace(ctx context.Context, uri habitat_syntax.SpaceURI) (err error) {
	if habitat_syntax.IsAtgrpConfigurationSpaceType(uri.SpaceType()) {
		return ErrReservedSpace
	}
	ctx, span := tracer.Start(ctx, "spaces.DeleteSpace", trace.WithAttributes(
		telemetry.Space(uri),
	))
	defer func() { telemetry.End(span, err) }()
	// everything after this point is idempotent — use a transaction
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Drop the records for this space
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRecord{}).Error; err != nil {
			return err
		}
		// And the blob references those records held.
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&blobRef{}).Error; err != nil {
			return err
		}

		// And the copies of external writers' records, with how far they were
		// fetched: the space's deletion event supersedes them.
		if err := tx.Unscoped().
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRemoteRecord{}).Error; err != nil {
			return err
		}
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRemoteSync{}).Error; err != nil {
			return err
		}

		// Drop the permissioned repos along with the records they cached a
		// hash of. They are the writer set listSpaces reads, so leaving them
		// behind would keep a deleted space on its writers' listings.
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRepo{}).Error; err != nil {
			return err
		}
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Delete(&spaceRepoHead{}).Error; err != nil {
			return err
		}

		// Drop the space itself
		deleteSpace := tx.
			Where(
				"owner = ? AND type = ? AND skey = ?",
				uri.SpaceAuthority(),
				uri.SpaceType(),
				uri.SpaceKey(),
			).
			Delete(&space{})
		if deleteSpace.Error != nil {
			return deleteSpace.Error
		}
		if deleteSpace.RowsAffected == 0 {
			return ErrSpaceNotFound
		}

		// Keep a tombstone so the space answers SpaceDeleted from now on.
		return tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "owner"}, {Name: "type"}, {Name: "skey"},
			},
			// A redeleted space is a new deletion, so it is sequenced again.
			DoUpdates: clause.AssignmentColumns([]string{"deleted_at", "seq"}),
		}).Create(&deletedSpace{
			Owner:     uri.SpaceAuthority(),
			Type:      uri.SpaceType(),
			Skey:      uri.SpaceKey(),
			DeletedAt: time.Now(),
		}).Error
	})
	if err != nil {
		return err
	}
	// Tell registered syncers the space is gone; see notify.Deliverer.
	s.notifier.NotifySpaceDeleted(ctx, uri)
	return nil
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

// DeleteRecord deletes one record, as a [WriteDelete] batch of
// [Store.ApplyWrites], except that a record or space that doesn't exist is
// not an error: there is nothing to delete.
func (s *Store) DeleteRecord(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey string,
) error {
	_, err := s.applyWrites(ctx, "spaces.DeleteRecord", uri, repo, batch(Write{
		Action: WriteDelete, Collection: collection, Rkey: syntax.RecordKey(rkey),
	}))
	if errors.Is(err, ErrRecordNotFound) || errors.Is(err, ErrSpaceNotFound) {
		return nil
	}
	return err
}

// setBlobRefs replaces the blob references held by one record with blobs; nil
// clears them, as when the record is deleted.
func setBlobRefs(
	tx *gorm.DB,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	blobs []atdata.Blob,
) error {
	if err := tx.
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ? AND collection = ? AND rkey = ?", repo, collection, rkey).
		Delete(&blobRef{}).Error; err != nil {
		return fmt.Errorf("failed to clear blob refs: %w", err)
	}
	if len(blobs) == 0 {
		return nil
	}
	refs := make([]blobRef, len(blobs))
	for i, b := range blobs {
		refs[i] = blobRef{
			Cid:        b.Ref.CID().String(),
			SpaceRef:   habitat_syntax.ToModel(space),
			Repo:       repo,
			Collection: collection,
			Rkey:       rkey,
		}
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&refs).Error; err != nil {
		return fmt.Errorf("failed to save blob refs: %w", err)
	}
	return nil
}

// BackfillBlobRefs inserts the blobRef rows for live records written before
// blob references were tracked, so their blobs stay readable through getBlob.
// It rebuilds each record's refs from its stored value, so it is safe to run
// more than once.
func BackfillBlobRefs(tx *gorm.DB) error {
	// spaceRecord has a composite primary key, which FindInBatches can't page
	// by, so page by rev, which is unique per record.
	const batchSize = 500
	var after syntax.TID
	for {
		var records []spaceRecord
		if err := tx.Where("rev > ?", after).Order("rev").Limit(batchSize).
			Find(&records).Error; err != nil {
			return fmt.Errorf("backfill blob refs: list records: %w", err)
		}
		for _, r := range records {
			parsed, err := r.decode()
			if err != nil {
				return fmt.Errorf("backfill blob refs: decode record %s/%s/%s/%s: %w",
					r.SpaceRef.URI(), r.Repo, r.Collection, r.Rkey, err)
			}
			if err := setBlobRefs(
				tx, r.SpaceRef.URI(), r.Repo, r.Collection, r.Rkey, atdata.ExtractBlobs(parsed),
			); err != nil {
				return fmt.Errorf("backfill blob refs: %w", err)
			}
		}
		if len(records) < batchSize {
			return nil
		}
		after = records[len(records)-1].Rev
	}
}

// BlobReferenced reports whether cid is referenced by some record within
// space, so getBlob can authorize a request without exposing which
// record does the referencing.
func (s *Store) BlobReferenced(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	c cid.Cid,
) (bool, error) {
	var ref blobRef
	err := s.db.WithContext(ctx).
		Scopes(habitat_syntax.InSpace(space)).Where("cid = ?", c.String()).
		First(&ref).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("check blob reference: %w", err)
	}
	return true, nil
}

// ListBlobCIDs returns the distinct blob CIDs referenced by records in one
// repo of a space, in ascending order. after is an exclusive lower bound (the
// previous page's last CID, empty for the first page) and limit caps the page.
func (s *Store) ListBlobCIDs(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	after string,
	limit int,
) ([]string, error) {
	q := s.db.WithContext(ctx).Model(&blobRef{}).
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ?", repo.String())
	if after != "" {
		q = q.Where("cid > ?", after)
	}
	var cids []string
	if err := q.Distinct("cid").Order("cid ASC").Limit(limit).
		Pluck("cid", &cids).Error; err != nil {
		return nil, fmt.Errorf("list blob cids: %w", err)
	}
	return cids, nil
}

// ApplyWrites applies a batch of creates, updates, puts and deletes to a
// repo atomically: either every write lands or none does. results is
// parallel to writes. A create of an existing record fails with
// [ErrRecordAlreadyExists]; an update or delete of a missing one fails with
// [ErrRecordNotFound]; a put creates or updates, whichever applies. Each
// write is assigned its own revision, except one that leaves its record
// unchanged, and the repo's syncers are notified once, with the final head.
//
// The same call writes a repo in a space whose authority is another host.
// This store then keeps the repo, its commit and its operation log as it
// does for any repo, but holds no row for the space itself: the space's
// revision, writer set and syncers belong to its authority, which is told of
// the repo's new state through the repo-update outbox. A space whose
// authority is hosted here and that doesn't exist is [ErrSpaceNotFound].
func (s *Store) ApplyWrites(
	ctx context.Context,
	spaceURI habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []Write,
) ([]WriteResult, error) {
	return s.applyWrites(ctx, "spaces.ApplyWrites", spaceURI, repo, batch(writes...))
}

// planWrites returns the writes of a batch. applyWrites calls it inside the
// batch's transaction, holding the repo's lock, so a batch worked out from
// the repo's records (see [Store.ClearRepo]) is worked out from exactly the
// records it then writes.
type planWrites func(tx *gorm.DB) ([]Write, error)

// batch is the plan of a batch whose writes are known in advance.
func batch(writes ...Write) planWrites {
	return func(*gorm.DB) ([]Write, error) { return writes, nil }
}

// applyWrites is the store's one write path: every record write, from a
// single put to a repo import, is a batch applied here, under the repo's lock
// and in one transaction, as one revision of the repo and of its space.
//
// A batch for a space this store holds no row for, whose authority is another
// host, is remote: it neither advances the space's revision nor tells local
// syncers, which only exist for spaces hosted here; its authority is told
// through the repo-update outbox instead. spanName names the trace span after
// the store method called.
func (s *Store) applyWrites(
	ctx context.Context,
	spanName string,
	spaceURI habitat_syntax.SpaceURI,
	repo syntax.DID,
	plan planWrites,
) (_ []WriteResult, err error) {
	ctx, span := tracer.Start(ctx, spanName, trace.WithAttributes(
		telemetry.Space(spaceURI),
		telemetry.Repo(repo),
	))
	defer func() { telemetry.End(span, err) }()
	hosted, err := s.CheckSpaceExists(ctx, spaceURI)
	if err != nil {
		return nil, fmt.Errorf("failed to get space: %w", err)
	}
	remote := false
	if !hosted {
		// A space whose authority is hosted here is ours to hold, so one that
		// doesn't exist is not found rather than remote.
		if remote, err = s.spaceHostedElsewhere(ctx, spaceURI); err != nil {
			return nil, err
		}
	}
	span.SetAttributes(attribute.Bool("habitat.space.remote", remote))

	var results []WriteResult
	var headRev syntax.TID
	var headHash []byte
	var prevSpaceRev, spaceRev syntax.TID
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, spaceURI, repo); err != nil {
			return err
		}
		writes, err := plan(tx)
		if err != nil {
			return err
		}
		span.SetAttributes(attribute.Int("habitat.writes", len(writes)))
		h, last, err := loadRepoHashForWrite(tx, spaceURI, repo)
		if err != nil {
			return fmt.Errorf("failed to load repo hash: %w", err)
		}
		results = make([]WriteResult, len(writes))
		for i, w := range writes {
			// Each rev sorts after the repo's head and the write before it,
			// whichever instance's clock minted those.
			rev := revAfter(s.clock, last)
			last = rev
			var changed bool
			results[i], changed, err = applyWrite(tx, spaceURI, repo, rev, w, &h)
			if err != nil {
				return err
			}
			if changed {
				headRev = rev
			}
		}
		if headRev == "" {
			return nil
		}
		headHash = h.Sum()
		// The batch is one revision of the space, however many records it wrote.
		if remote {
			// The authority learns of the write from this repo's host, so the
			// announcement commits with the write.
			if err := s.repoUpdates.QueueRepoUpdate(
				ctx, tx, spaceURI, repo, headRev,
			); err != nil {
				return fmt.Errorf("queue repo update: %w", err)
			}
		} else {
			prevSpaceRev, spaceRev, err = s.advanceSpaceRev(tx, spaceURI)
			if err != nil {
				return err
			}
		}
		// The row is kept when the last record goes: an empty repo stays in
		// the writer set and answers with the empty digest at its new rev.
		return saveRepoHash(tx, spaceURI, repo, h, headRev, spaceRev)
	})
	if err != nil {
		return nil, fmt.Errorf("apply writes: %w", err)
	}
	var uris []habitat_syntax.SpaceRecordURI
	for _, r := range results {
		if r.URI != "" {
			uris = append(uris, r.URI)
		}
	}
	span.SetAttributes(telemetry.RecordURIs(uris))
	if len(uris) == 1 {
		span.SetAttributes(telemetry.Record(uris[0])...)
	}
	if headRev != "" {
		span.SetAttributes(telemetry.Rev(headRev.String()))
		if !remote {
			// Best-effort: notify registered syncers that this repo advanced.
			s.notifier.NotifyWrite(
				ctx, spaceURI, repo, headRev, headHash, spaceRev, prevSpaceRev)
		}
	}
	return results, nil
}

// applyWrite applies one write of a batch at rev and folds it into the repo's
// LtHash h. A put is resolved here, against the record as the batch has left
// it so far: it creates the record if there is none and updates it otherwise.
// changed is false for a write that leaves the record as it was, an update or
// put of the value it already holds, which takes no revision.
func applyWrite(
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	rev syntax.TID,
	w Write,
	h *spacecommit.LtHash,
) (_ WriteResult, changed bool, _ error) {
	rkey := w.Rkey
	if rkey == "" && (w.Action == WriteCreate || w.Action == WritePut) {
		rkey = syntax.RecordKey(rev)
	}
	uri := habitat_syntax.ConstructSpaceRecordURI(space, repo, w.Collection, rkey)
	var existing spaceRecord
	err := tx.
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ? AND collection = ? AND rkey = ?", repo, w.Collection, rkey).
		First(&existing).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return WriteResult{}, false, fmt.Errorf("failed to get existing record: %w", err)
	}
	exists := err == nil
	if w.SwapCID != "" && (!exists || existing.Cid != w.SwapCID) {
		return WriteResult{}, false, fmt.Errorf("%s: %w", uri, ErrRecordChanged)
	}

	switch w.Action {
	case WriteCreate:
		if exists {
			return WriteResult{}, false, fmt.Errorf("%s: %w", uri, ErrRecordAlreadyExists)
		}
	case WriteUpdate:
		if !exists {
			return WriteResult{}, false, fmt.Errorf("%s: %w", uri, ErrRecordNotFound)
		}
	case WritePut:
	case WriteDelete:
		if !exists {
			return WriteResult{}, false, fmt.Errorf("%s: %w", uri, ErrRecordNotFound)
		}
		if err := tx.Model(&spaceRecord{}).
			Scopes(habitat_syntax.InSpace(space)).
			Where("repo = ? AND collection = ? AND rkey = ?", repo, w.Collection, rkey).
			Updates(map[string]any{
				"deleted_at": time.Now(),
				"rev":        rev,
				"prev_cid":   existing.Cid,
				"seq":        0,
			}).Error; err != nil {
			return WriteResult{}, false, fmt.Errorf("delete record: %w", err)
		}
		h.Remove(spacecommit.RecordElement(w.Collection, rkey, existing.Cid))
		// A deleted record no longer authorizes reads of the blobs it referenced.
		if err := setBlobRefs(tx, space, repo, w.Collection, rkey, nil); err != nil {
			return WriteResult{}, false, err
		}
		return WriteResult{URI: uri}, true, nil
	default:
		return WriteResult{}, false, fmt.Errorf("unknown write action %q", w.Action)
	}

	newCid := w.Value.cid
	result := WriteResult{URI: uri, Cid: &newCid}
	if exists {
		if existing.Cid == newCid.String() {
			return result, false, nil
		}
		h.Remove(spacecommit.RecordElement(w.Collection, rkey, existing.Cid))
	}
	h.Add(spacecommit.RecordElement(w.Collection, rkey, newCid.String()))
	if err := tx.Save(&spaceRecord{
		Repo:       repo,
		SpaceRef:   habitat_syntax.ToModel(space),
		Collection: w.Collection,
		Rkey:       rkey,
		ValueJSON:  w.Value.json,
		Rev:        rev,
		PrevCid:    existing.Cid,
		Cid:        newCid.String(),
	}).Error; err != nil {
		return WriteResult{}, false, fmt.Errorf("failed to save record: %w", err)
	}
	// Clear this record's prior blob references and set them to exactly what
	// its new value references.
	if err := setBlobRefs(tx, space, repo, w.Collection, rkey, w.Value.blobs); err != nil {
		return WriteResult{}, false, err
	}
	return result, true, nil
}

// Models returns the GORM models this package persists. Their tables are
// created by db.Migrate.
func Models() []any {
	return []any{
		&space{},
		&spaceRecord{},
		&spaceRepo{},
		&spaceRepoHead{},
		&blobRef{},
		&deletedSpace{},
		&spaceEventSeq{},
		&spaceRemoteRecord{},
		&spaceRemoteSync{},
	}
}
