package spaces

import (
	"context"
	"encoding/json"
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

	"github.com/habitat-network/habitat/internal/db"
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
// getSpaceCredential keeps answering SpaceDeleted to syncers that missed the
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
// PutRecord keeps it in sync by clearing a record's prior refs and
// re-inserting the ones extracted from its new value on every write.
type blobRef struct {
	Cid string `gorm:"primaryKey"`
	// SpaceRef holds the parts of Space and is the key
	SpaceRef   habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo       syntax.DID                   `gorm:"primaryKey"`
	Collection syntax.NSID                  `gorm:"primaryKey"`
	Rkey       syntax.RecordKey             `gorm:"primaryKey"`
}

// spaceRepo caches a permissioned repo's LtHash so reads (listRepos,
// listRepoOps commit) don't rescan every record. State is the 2048-byte LtHash
// buffer, maintained incrementally in the write path (folded in on put, out on
// delete). Rev tracks the repo's latest write revision. The row outlives the
// repo's last record: per the spaces proposal a cleared repo stays in the
// writer set and answers with the empty (all-zero) state at its new rev.
//
// Remote marks a row registered from an inbound notifyWrite rather than a
// local PutRecord/DeleteRecord: the repo's records live on its own PDS, not in
// this space's spaceRecord table, so Hash holds the reported commit digest
// directly rather than the raw LtHash state a local write can fold into. Every
// call site that reads local record state (RepoSnapshot, ListRepoOps,
// RepoHead, RepoHeadCommit) must treat a Remote row as holding no local
// records; only ListRepos, which just reports the repo set and its last-known
// digest, reads Hash directly for such a row.
type spaceRepo struct {
	// SpaceRef holds the parts of Space and is the key
	SpaceRef habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo     syntax.DID                   `gorm:"primaryKey"`
	Hash     []byte
	Rev      syntax.TID
	// SpaceRev is the space revision at this repo's latest write, so listRepos
	// can return only the repos that changed since a given space revision.
	SpaceRev syntax.TID
	Remote   bool
	// Removed marks a repo the space authority took out of the writer set
	// with removeWriter. The row is kept as a tombstone so listWriters can
	// report the removal to syncers; any later write clears it.
	Removed   bool
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt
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

// Store defines the persistence interface for spaces
type Store interface {
	// Space operations

	// CreateSpace creates a space governed by policy, which every space must
	// have. A policy that doesn't validate returns ErrInvalidPolicy, and a
	// group policy, which must be published as well, ErrUnsupportedPolicy.
	CreateSpace(
		ctx context.Context,
		authority syntax.DID,
		spaceType syntax.NSID,
		skey habitat_syntax.SpaceKey,
		policy Policy,
	) (habitat_syntax.SpaceURI, error)
	// Delete a space and all of its corresponding records
	DeleteSpace(ctx context.Context, uri habitat_syntax.SpaceURI) error
	// ListSpaces returns the URIs of the spaces `member` holds a permissioned
	// repo in — the spaces it has written at least one record to — most
	// recently written first. A space `member` owns but has never written to is
	// not listed, and neither is one whose records it has since deleted.
	ListSpaces(
		ctx context.Context,
		member syntax.DID,
		filterOwner *syntax.DID,
		filterType *syntax.NSID,
	) ([]habitat_syntax.SpaceURI, error)
	CheckSpaceExists(ctx context.Context, uri habitat_syntax.SpaceString) (bool, error)
	// GetSpacePolicy returns the space's policy, or ErrSpaceNotFound.
	GetSpacePolicy(ctx context.Context, uri habitat_syntax.SpaceURI) (Policy, error)
	// GetRawSpacePolicy returns the space's stored policy object unparsed,
	// which is empty for a space stored without one, or ErrSpaceNotFound.
	GetRawSpacePolicy(ctx context.Context, uri habitat_syntax.SpaceURI) (json.RawMessage, error)
	// SetSpacePolicy replaces the space's policy wholesale, or returns
	// ErrSpaceNotFound.
	SetSpacePolicy(ctx context.Context, uri habitat_syntax.SpaceURI, policy Policy) error
	setGroupSpacePolicy(ctx context.Context, uri habitat_syntax.SpaceURI, policy Policy) error
	// IsSpaceDeleted reports whether the space was deleted and hasn't been
	// recreated since. A space that never existed is not deleted.
	IsSpaceDeleted(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error)
	// SpaceRev returns the space's current revision, or ErrSpaceNotFound.
	SpaceRev(ctx context.Context, uri habitat_syntax.SpaceURI) (syntax.TID, error)

	// Member operations
	ListRepos(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
	) ([]RepoInfo, error)
	// ListReposSince returns the space's current revision and the repos that
	// were written at a space revision after since; an empty since lists every
	// repo. The space revision is read before the repos, so it never runs ahead
	// of the returned data.
	ListReposSince(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		since syntax.TID,
	) (syntax.TID, []RepoInfo, error)

	// ListWritersSince is like ListReposSince but also returns repos removed
	// from the writer set (with Removed set), so a syncer learns of removals.
	ListWritersSince(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		since syntax.TID,
	) (syntax.TID, []RepoInfo, error)
	// RemoveWriter takes repo out of the space's writer set at a fresh space
	// revision. It does nothing if repo is not a writer. The repo is added
	// back by its next write. Records the repo holds are untouched.
	RemoveWriter(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
	) error

	// ImportWriters records the writers a space meta archive carries, for a
	// space migrated here: each is tracked as a repo at the revision and
	// commit data the archive reports, as for a repo registered by
	// RegisterRemoteWrite, since its records are not held here until the
	// repo's own account imports them. A repo this host already tracks is left
	// as it is. The space's revision moves up to the newest of the writers', so
	// revisions stay monotonic across the migration. Returns ErrSpaceNotFound
	// if the space does not exist.
	ImportWriters(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		writers []MetaWriter,
	) error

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
	RegisterRemoteWrite(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		rev syntax.TID,
		hash []byte,
	) error

	// External repos' records
	//
	// The space host fetches the records of its external writers (Remote
	// repos, see RegisterRemoteWrite) from their own PDSes so its event log
	// carries them; see package remotesync. They are kept apart from the
	// records written through this host and served only by the event log.
	//
	// GetRemoteRepo returns how far an external writer has been fetched, or
	// ErrRepoNotRemote if repo isn't one.
	GetRemoteRepo(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
	) (RemoteRepo, error)
	// ListRemoteReposBehind lists the external writers whose PDS reported a
	// rev past what has been fetched.
	ListRemoteReposBehind(ctx context.Context) ([]RemoteRepo, error)
	// ApplyRemoteSync stores a batch of ops fetched from an external writer
	// and the fetch position after it, in one transaction. Each op becomes
	// its record's latest write in the event log.
	ApplyRemoteSync(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		sync RemoteSync,
	) error

	// Record operations
	//
	// PutRecord takes the record value as a [MarshaledRecord] — callers must
	// validate and marshal user input via [MarshalRecord] before calling
	// PutRecord.
	PutRecord(
		ctx context.Context,
		space habitat_syntax.SpaceString,
		owner syntax.DID,
		collection syntax.NSID,
		rkey syntax.RecordKey,
		value MarshaledRecord,
	) (habitat_syntax.SpaceRecordURI, *cid.Cid, error)
	GetRecord(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		owner syntax.DID,
		collection syntax.NSID,
		rkey syntax.RecordKey,
	) (*Record, error)
	// GetRecords batch-fetches the records identified by uris, in one query.
	// A uri with no matching record is simply absent from the result (not an
	// error); the result order is not guaranteed to match uris. uris may span
	// different spaces and collections, so each returned Record carries its
	// Space.
	GetRecords(
		ctx context.Context,
		uris []habitat_syntax.SpaceRecordURI,
	) ([]Record, error)
	ListRecords(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		collection *syntax.NSID,
	) ([]Record, error)
	// RepoSnapshot returns a repo's head commit together with its record
	// blocks, read as of the same point: on Postgres both reads happen inside
	// the same advisory-locked transaction PutRecord/DeleteRecord use, so a
	// concurrent write cannot land between them, and the commit is built from
	// that same frozen rev/hash. commit is nil when the repo has never been
	// written in the space; a cleared repo has a commit and no blocks.
	RepoSnapshot(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
	) (commit *spacecommit.Commit, blocks []recordBlock, err error)
	DeleteRecord(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		collection syntax.NSID,
		rkey string,
	) error

	// BlobReferenced reports whether cid is referenced by some record within
	// space, so getBlob can authorize a request without exposing which
	// record does the referencing.
	BlobReferenced(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		c cid.Cid,
	) (bool, error)

	// ApplyWrites applies a batch of creates, updates, and deletes to a repo
	// atomically: either every write lands or none does. results is parallel to
	// writes. A create of an existing record fails with
	// [ErrRecordAlreadyExists]; an update or delete of a missing one fails with
	// [ErrRecordNotFound]. Each write is assigned its own revision, and the
	// repo's syncers are notified once, with the final head.
	ApplyWrites(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		writes []Write,
	) ([]WriteResult, error)
	// ApplyRemoteWrites is ApplyWrites for a repo in a space whose authority is
	// another host. This store keeps the repo, its commit and its operation
	// log as it does for any repo, but holds no row for the space itself: the
	// space's revision, writer set and syncers belong to its authority, which
	// the caller notifies of the repo's new state. It returns ErrSpaceHostedHere
	// if the space exists here.
	ApplyRemoteWrites(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		writes []Write,
	) ([]WriteResult, error)
	// HostedElsewhere reports whether space is one this store holds no row for
	// and whose authority is another host, so its repos are written with
	// ApplyRemoteWrites. A space whose authority is hosted here and that
	// doesn't exist is ErrSpaceNotFound.
	HostedElsewhere(ctx context.Context, space habitat_syntax.SpaceURI) (bool, error)
	// ClaimRepoUpdates leases up to limit due notifyRepoUpdate calls: one per
	// repo written through ApplyRemoteWrites, carrying its newest state. A
	// lease lasts half a minute; the attempt is counted when it is claimed, and
	// an update that has been attempted eight times, or is a day old, is
	// dropped.
	ClaimRepoUpdates(ctx context.Context, now time.Time, limit int) ([]RepoUpdate, error)
	// CompleteRepoUpdate settles a claimed update. It reports false, and does
	// nothing, if the lease is no longer the current one: the repo advanced, or
	// the lease expired. A retry backs off exponentially.
	CompleteRepoUpdate(
		ctx context.Context,
		update RepoUpdate,
		now time.Time,
		outcome UpdateOutcome,
	) (bool, error)

	// Oplog operations
	//
	// ListRepoOps returns a repo's operations within a space after a given
	// revision, ordered by revision ascending, for incremental sync. commit is
	// the repo's current commit, returned with every page as the proposal
	// requires. The head is read inside the same locked transaction as the
	// ops, so on the last page (fewer than limit ops) it is the commit over
	// exactly the state these ops leave the caller at, never a write that
	// landed between the two reads. commit is nil when the repo has never
	// been written.
	ListRepoOps(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		since string,
		limit int,
	) (ops []Record, commit *spacecommit.Commit, err error)

	// RepoHead returns a repo's current head revision and LtHash commit hash.
	// found is false when the repo has never been written in the space; a
	// repo whose records were all deleted is found, with the empty digest.
	RepoHead(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
	) (rev string, hash []byte, found bool, err error)

	// ListRepoHeads returns the latest oplog revision of every repo with local
	// records, across all spaces, read from the oplog: a deletion counts as
	// a revision, so a repo whose records were all deleted is still listed at
	// the revision of its last deletion. Consumers of [Store.ListRepoOps]
	// compare it with their own cursor to find repos they are behind on.
	ListRepoHeads(ctx context.Context) ([]RepoHead, error)

	// RepoHeadCommit returns the commit over a repo's current head
	// state. commit is nil when the repo has never been written in the space.
	RepoHeadCommit(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
	) (commit *spacecommit.Commit, err error)

	// Event log
	//
	// SequenceEvents gives every committed write that has no seq yet the next
	// seqs of the event log, and returns the log's head: its latest seq, or 0
	// when it is empty. Writes leave their row pending rather than taking a
	// seq themselves, so they never contend on the log; sequencing runs on its
	// own and only ever sees committed rows, which is what keeps seqs
	// becoming visible in order. Records are sequenced in rev order, then
	// records fetched from external writers in rev order, then space
	// deletions.
	SequenceEvents(ctx context.Context) (EventSeq, error)
	// ListEvents returns the sequenced events at seq >= cursor that match
	// filter, in seq order, at most limit of them. Fewer than limit means the
	// caller has reached the head.
	ListEvents(
		ctx context.Context,
		filter EventFilter,
		cursor EventSeq,
		limit int,
	) ([]Event, error)

	// WithTx returns a copy of the store scoped to the given transaction, so its
	// DB writes participate in a caller-managed transaction. FGA writes are not
	// transactional with the DB, but callers run them inside the same closure so
	// a DB rollback follows an FGA failure.
	db.Store[Store]
}

// WriteAction is the kind of operation a [Write] performs.
type WriteAction string

const (
	WriteCreate WriteAction = "create"
	WriteUpdate WriteAction = "update"
	WriteDelete WriteAction = "delete"
)

// Write is a single operation in an [Store.ApplyWrites] batch. Rkey may be
// empty only for WriteCreate, in which case one is generated. Value is unused
// by WriteDelete.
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
	ErrSpaceNotFound = errors.New("space not found")
	// ErrSpaceHostedHere is returned by ApplyRemoteWrites for a space this
	// store hosts, whose repos are written through the ordinary paths.
	ErrSpaceHostedHere     = errors.New("space is hosted here")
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

type store struct {
	db       *gorm.DB
	clock    *syntax.TIDClock
	notifier Notifier
	local    LocalIdentities
}

var _ Store = &store{}

// NewStore creates a spaces store. notifier may be nil to disable notifyWrite
// delivery. local says which accounts this server hosts, for
// [Store.ApplyRemoteWrites].
func NewStore(
	db *gorm.DB,
	notifier Notifier,
	local LocalIdentities,
) (*store, error) {
	return &store{
		db:       db,
		clock:    syntax.NewTIDClock(0),
		notifier: notifier,
		local:    local,
	}, nil
}

// WithTx implements [Store], returning a store whose DB operations run on tx.
func (s *store) WithTx(tx *gorm.DB) Store {
	return s.withTx(tx)
}

func (s *store) withTx(tx *gorm.DB) *store {
	return &store{
		db:       tx,
		clock:    s.clock,
		notifier: s.notifier,
		local:    s.local,
	}
}

func (s *store) CreateSpace(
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

func (s *store) ListSpaces(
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
	// only while it has records there. A Remote row's records live on the
	// repo's own host, so it is listed as written.
	query := s.db.WithContext(ctx).
		Model(&spaceRepo{}).
		Where("repo = ?", member).
		Where(`remote = ? OR EXISTS (
			SELECT 1 FROM space_records r
			WHERE r.space_owner = space_repos.space_owner
				AND r.space_type = space_repos.space_type
				AND r.space_skey = space_repos.space_skey
				AND r.repo = space_repos.repo
				AND r.deleted_at IS NULL
		)`, true)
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
func (s *store) CheckSpaceExists(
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
func (s *store) spaceHostedElsewhere(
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

// HostedElsewhere implements [Store].
func (s *store) HostedElsewhere(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
) (bool, error) {
	exists, err := s.CheckSpaceExists(ctx, uri)
	if err != nil {
		return false, fmt.Errorf("check space exists: %w", err)
	}
	if exists {
		return false, nil
	}
	return s.spaceHostedElsewhere(ctx, uri)
}

// SpaceRev implements [Store].
func (s *store) SpaceRev(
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

// IsSpaceDeleted implements [Store].
func (s *store) IsSpaceDeleted(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error) {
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
	var row spaceRepo
	err := tx.Unscoped().
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ?", repo).
		First(&row).
		Error
	if errors.Is(err, gorm.ErrRecordNotFound) || row.DeletedAt.Valid {
		return spacecommit.LtHash{}, "", false, nil
	}
	if err != nil {
		return spacecommit.LtHash{}, "", false, err
	}
	if row.Remote {
		// Remote rows hold a reported digest, not a raw LtHash state this
		// host can fold or serve records against — treat as "holds no local
		// records" for every local-data read path. Writes rebuild the state
		// instead; see loadRepoHashForWrite.
		return spacecommit.LtHash{}, "", false, nil
	}
	return spacecommit.Load(row.Hash), row.Rev, true, nil
}

// loadRepoHashForWrite reads the LtHash state a local write folds into. With
// no local state cached (no row, or a Remote row, which holds only a digest
// the repo's own PDS reported), the state is rebuilt from the records this
// host holds for the repo. That is the empty state for a repo never written
// here, but a repo written here before its PDS reported it still has those
// records, and the commit must cover every record the repo serves.
func loadRepoHashForWrite(
	tx *gorm.DB,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
) (spacecommit.LtHash, error) {
	h, _, found, err := loadRepoHash(tx, space, repo)
	if err != nil || found {
		return h, err
	}
	var rows []spaceRecord
	if err := tx.
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ?", repo).
		Select("collection", "rkey", "cid").
		Find(&rows).Error; err != nil {
		return spacecommit.LtHash{}, fmt.Errorf("rebuild repo hash: %w", err)
	}
	for _, row := range rows {
		h.Add(spacecommit.RecordElement(row.Collection, row.Rkey, row.Cid))
	}
	return h, nil
}

// saveRepoHash persists a repo's LtHash state and rev for a locally-written
// repo.
func saveRepoHash(
	tx *gorm.DB,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
	h spacecommit.LtHash,
	rev syntax.TID,
	spaceRev syntax.TID,
) error {
	return tx.Save(&spaceRepo{
		SpaceRef: habitat_syntax.ToModel(space),
		Repo:     repo,
		Hash:     h.State(),
		Rev:      rev,
		SpaceRev: spaceRev,
	}).Error
}

// saveRemoteRepoHash persists a remotely-written repo's reported commit digest
// and rev, marking the row Remote so local-data reads know not to serve
// records for it out of this space's own tables.
func saveRemoteRepoHash(
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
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
		Remote:   true,
	}).Error
}

// advanceSpaceRev moves the space's revision to a fresh TID inside tx and
// returns the previous and new revisions. The space row is locked for the
// update so concurrent writes to different repos in the space are sequenced:
// each sees the revision the one before it produced as its previous revision.
func (s *store) advanceSpaceRev(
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
	cur := s.clock.Next()
	if err := tx.Model(&space{}).
		Where("owner = ? AND type = ? AND skey = ?",
			uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey()).
		Update("rev", cur).Error; err != nil {
		return "", "", fmt.Errorf("advance space rev: %w", err)
	}
	return sp.Rev, cur, nil
}

// lockRepo acquires the per-repo advisory lock PutRecord/DeleteRecord hold for
// their whole write, so a read inside the same transaction cannot race a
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

func (s *store) ListRepos(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
) ([]RepoInfo, error) {
	_, repos, err := s.ListReposSince(ctx, uri, "")
	return repos, err
}

// ListReposSince implements [Store].
func (s *store) ListReposSince(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	since syntax.TID,
) (syntax.TID, []RepoInfo, error) {
	return s.listRepos(ctx, uri, since, false)
}

// ListWritersSince implements [Store].
func (s *store) ListWritersSince(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	since syntax.TID,
) (syntax.TID, []RepoInfo, error) {
	return s.listRepos(ctx, uri, since, true)
}

// RemoveWriter implements [Store].
func (s *store) RemoveWriter(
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
func (s *store) listRepos(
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
		digest := row.Hash
		if !row.Remote {
			// Local rows store the raw LtHash state; derive the digest.
			h := spacecommit.Load(row.Hash)
			digest = h.Sum()
		}
		repos[i] = RepoInfo{
			DID:      row.Repo,
			Rev:      string(row.Rev),
			Hash:     digest,
			SpaceRev: row.SpaceRev,
			Removed:  row.Removed,
		}
	}
	return sp.Rev, repos, nil
}

// RegisterRemoteWrite implements [Store].
func (s *store) RegisterRemoteWrite(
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
			return nil
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("load repo: %w", err)
		}
		prevSpaceRev, spaceRev, err = s.advanceSpaceRev(tx, uri)
		if err != nil {
			return err
		}
		return saveRemoteRepoHash(tx, uri, repo, hash, rev, spaceRev)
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

// ImportWriters implements [Store].
func (s *store) ImportWriters(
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
			if err := saveRemoteRepoHash(
				tx, uri, w.DID, w.Data, w.RepoRev, w.SpaceRev,
			); err != nil {
				return fmt.Errorf("save writer %s: %w", w.DID, err)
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

func (s *store) PutRecord(
	ctx context.Context,
	spaceRef habitat_syntax.SpaceString,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	value MarshaledRecord,
) (_ habitat_syntax.SpaceRecordURI, _ *cid.Cid, err error) {
	spaceURI := habitat_syntax.ConstructSpaceURI(
		spaceRef.SpaceAuthority(), spaceRef.SpaceType(), spaceRef.SpaceKey())
	ctx, span := tracer.Start(ctx, "spaces.PutRecord", trace.WithAttributes(
		telemetry.Space(spaceURI),
		telemetry.Repo(repo),
		telemetry.Collection(collection),
	))
	defer func() { telemetry.End(span, err) }()
	ok, err := s.CheckSpaceExists(ctx, spaceRef)
	if err != nil {
		return "", nil, fmt.Errorf("failed to get space: %w", err)
	} else if !ok {
		return "", nil, ErrSpaceNotFound
	}
	span.SetAttributes(attribute.Int("habitat.record.cbor_bytes", len(value.cbor)))
	// value carries everything derived from the record bytes, computed once by
	// [MarshalRecord]: its CID, JSON form, and blob references.
	newCid := value.cid
	newCidStr := newCid.String()

	var recordURI habitat_syntax.SpaceRecordURI
	var newRev syntax.TID
	var repoHash []byte
	var prevSpaceRev, spaceRev syntax.TID
	var skipped bool
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, spaceRef, repo); err != nil {
			return err
		}
		tid := s.clock.Next()
		newRev = tid
		if rkey == "" {
			rkey = syntax.RecordKey(tid)
		}
		recordURI = habitat_syntax.ConstructSpaceRecordURI(spaceRef, repo, collection, rkey)

		h, err := loadRepoHashForWrite(tx, spaceRef, repo)
		if err != nil {
			return fmt.Errorf("failed to load repo hash: %w", err)
		}
		// Maintain the cached LtHash: fold out this record's previous element (if
		// it already existed) and fold in the new one, then advance the rev.
		var existing spaceRecord
		err = tx.
			Scopes(
				habitat_syntax.InSpace(spaceRef),
			).Where("repo = ? AND collection = ? AND rkey = ?", repo, collection, rkey).
			First(&existing).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("failed to get existing record: %w", err)
		} else if err == nil {
			// previous record exists
			if newCidStr == existing.Cid {
				// if the new cid is the same as the previous one, we don't update the rev
				skipped = true
				return nil
			}
			// otherwise, remove the prev element from hash
			h.Remove(spacecommit.RecordElement(collection, rkey, existing.Cid))
		}
		h.Add(spacecommit.RecordElement(collection, rkey, newCidStr))
		prevSpaceRev, spaceRev, err = s.advanceSpaceRev(tx, spaceRef)
		if err != nil {
			return err
		}
		if err := saveRepoHash(tx, spaceRef, repo, h, tid, spaceRev); err != nil {
			return fmt.Errorf("failed to save repo hash: %w", err)
		}
		repoHash = h.Sum()

		// Clear this record's prior blob references and set them to exactly
		// what its new value references.
		if err := setBlobRefs(tx, spaceRef, repo, collection, rkey, value.blobs); err != nil {
			return err
		}

		return tx.Save(&spaceRecord{
			Repo:       repo,
			SpaceRef:   habitat_syntax.ToModel(spaceRef),
			Collection: collection,
			Rkey:       rkey,
			ValueJSON:  value.json,
			Rev:        tid,
			PrevCid:    existing.Cid,
			Cid:        newCidStr,
		}).Error
	})
	if err != nil {
		return "", nil, fmt.Errorf("failed to create record: %w", err)
	}
	// The rkey is only known here when the caller left it to the store.
	span.SetAttributes(append(telemetry.Record(recordURI),
		telemetry.Rev(newRev.String()),
		attribute.Bool("habitat.record.unchanged", skipped),
	)...)
	if !skipped {
		// Best-effort: notify registered syncers that this repo advanced.
		s.notifier.NotifyWrite(ctx, spaceURI, repo, newRev, repoHash, spaceRev, prevSpaceRev)
	}
	return recordURI, &newCid, nil
}

func (s *store) GetRecord(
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

func (s *store) GetRecords(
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

func (s *store) ListRecords(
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

func (s *store) RepoSnapshot(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
) (commit *spacecommit.Commit, blocks []recordBlock, err error) {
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
		blocks = make([]recordBlock, len(rows))
		for i, row := range rows {
			raw, err := row.cbor()
			if err != nil {
				return fmt.Errorf("record %s/%s: %w", row.Collection, row.Rkey, err)
			}
			blocks[i] = recordBlock{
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

func (s *store) DeleteSpace(ctx context.Context, uri habitat_syntax.SpaceURI) (err error) {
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
	// Tell registered syncers the space is gone. The notifier persists and
	// retries the deliveries; see notify.Deliverer.
	s.notifier.NotifySpaceDeleted(ctx, uri)
	return nil
}

func (s *store) ListRepoOps(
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

func (s *store) RepoHead(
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

// ListRepoHeads implements [Store].
func (s *store) ListRepoHeads(ctx context.Context) (_ []RepoHead, err error) {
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

// RepoHeadCommit implements [Store].
func (s *store) RepoHeadCommit(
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

func (s *store) DeleteRecord(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey string,
) (err error) {
	ctx, span := tracer.Start(ctx, "spaces.DeleteRecord", trace.WithAttributes(
		telemetry.Record(habitat_syntax.ConstructSpaceRecordURI(
			uri, repo, collection, syntax.RecordKey(rkey)))...,
	))
	defer func() { telemetry.End(span, err) }()
	var rev syntax.TID
	var hash []byte
	var prevSpaceRev, spaceRev syntax.TID
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, uri, repo); err != nil {
			return err
		}
		var rows []spaceRecord
		if err := tx.
			Scopes(habitat_syntax.InSpace(uri)).
			Where("repo = ? AND collection = ? AND rkey = ?", repo, collection, rkey).
			Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		// Read before the delete below, which a rebuilt state would miss.
		h, err := loadRepoHashForWrite(tx, uri, repo)
		if err != nil {
			return err
		}
		rev = s.clock.Next()
		if err := tx.Model(&spaceRecord{}).
			Scopes(habitat_syntax.InSpace(uri)).
			Where("repo = ? AND collection = ? AND rkey = ?", repo, collection, rkey).
			Updates(map[string]any{
				"deleted_at": time.Now(),
				"rev":        rev,
				"prev_cid":   rows[0].Cid,
				"seq":        0,
			}).Error; err != nil {
			return fmt.Errorf("delete record: %w", err)
		}
		// A deleted record no longer authorizes reads of the blobs it referenced.
		if err := setBlobRefs(tx, uri, repo, collection, syntax.RecordKey(rkey), nil); err != nil {
			return err
		}
		// Fold the deleted records out of the cached LtHash.
		for _, row := range rows {
			h.Remove(spacecommit.RecordElement(row.Collection, row.Rkey, row.Cid))
		}
		hash = h.Sum()
		prevSpaceRev, spaceRev, err = s.advanceSpaceRev(tx, uri)
		if err != nil {
			return err
		}
		// The row is kept when the last record goes: an empty repo stays in
		// the writer set and answers with the empty digest at its new rev.
		return saveRepoHash(tx, uri, repo, h, rev, spaceRev)
	})
	if err != nil {
		return err
	}
	span.SetAttributes(attribute.Bool("habitat.record.found", rev != ""))
	if rev != "" {
		span.SetAttributes(telemetry.Rev(rev.String()))
		// Best-effort: notify registered syncers that this repo advanced.
		s.notifier.NotifyWrite(ctx, uri, repo, rev, hash, spaceRev, prevSpaceRev)
	}
	return nil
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

// BlobReferenced implements [Store].
func (s *store) BlobReferenced(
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

// ApplyWrites implements [Store].
func (s *store) ApplyWrites(
	ctx context.Context,
	spaceURI habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []Write,
) ([]WriteResult, error) {
	return s.applyWrites(ctx, spaceURI, repo, writes, false)
}

// ApplyRemoteWrites implements [Store].
func (s *store) ApplyRemoteWrites(
	ctx context.Context,
	spaceURI habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []Write,
) ([]WriteResult, error) {
	return s.applyWrites(ctx, spaceURI, repo, writes, true)
}

// applyWrites applies a batch to a repo. A remote batch is one for a space
// this store holds no row for: it neither advances the space's revision nor
// tells local syncers, which only exist for spaces hosted here.
func (s *store) applyWrites(
	ctx context.Context,
	spaceURI habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []Write,
	remote bool,
) (_ []WriteResult, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ApplyWrites", trace.WithAttributes(
		telemetry.Space(spaceURI),
		telemetry.Repo(repo),
		attribute.Int("habitat.writes", len(writes)),
		attribute.Bool("habitat.space.remote", remote),
	))
	defer func() { telemetry.End(span, err) }()
	ok, err := s.CheckSpaceExists(ctx, spaceURI)
	if err != nil {
		return nil, fmt.Errorf("failed to get space: %w", err)
	} else if remote && ok {
		return nil, ErrSpaceHostedHere
	} else if !remote && !ok {
		return nil, ErrSpaceNotFound
	} else if remote {
		// A space whose authority is hosted here is ours to hold, so one that
		// doesn't exist is not found rather than remote.
		if _, err := s.spaceHostedElsewhere(ctx, spaceURI); err != nil {
			return nil, err
		}
	}

	results := make([]WriteResult, len(writes))
	var headRev syntax.TID
	var headHash []byte
	var prevSpaceRev, spaceRev syntax.TID
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, spaceURI, repo); err != nil {
			return err
		}
		h, err := loadRepoHashForWrite(tx, spaceURI, repo)
		if err != nil {
			return fmt.Errorf("failed to load repo hash: %w", err)
		}
		var changed bool
		for i, w := range writes {
			rev := s.clock.Next()
			rkey := w.Rkey
			if rkey == "" && w.Action == WriteCreate {
				rkey = syntax.RecordKey(rev)
			}
			uri := habitat_syntax.ConstructSpaceRecordURI(spaceURI, repo, w.Collection, rkey)
			var existing spaceRecord
			err := tx.
				Scopes(
					habitat_syntax.InSpace(spaceURI),
				).Where("repo = ? AND collection = ? AND rkey = ?", repo, w.Collection, rkey).
				First(&existing).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("failed to get existing record: %w", err)
			}
			exists := err == nil
			if w.SwapCID != "" && (!exists || existing.Cid != w.SwapCID) {
				return fmt.Errorf("%s: %w", uri, ErrRecordChanged)
			}

			switch w.Action {
			case WriteCreate, WriteUpdate:
				if w.Action == WriteCreate && exists {
					return fmt.Errorf("%s: %w", uri, ErrRecordAlreadyExists)
				}
				if w.Action == WriteUpdate && !exists {
					return fmt.Errorf("%s: %w", uri, ErrRecordNotFound)
				}
				newCid := w.Value.cid
				results[i] = WriteResult{URI: uri, Cid: &newCid}
				if exists {
					if existing.Cid == newCid.String() {
						// Unchanged update: no new rev, same as PutRecord.
						continue
					}
					h.Remove(spacecommit.RecordElement(w.Collection, rkey, existing.Cid))
				}
				h.Add(spacecommit.RecordElement(w.Collection, rkey, newCid.String()))
				if err := tx.Save(&spaceRecord{
					Repo:       repo,
					SpaceRef:   habitat_syntax.ToModel(spaceURI),
					Collection: w.Collection,
					Rkey:       rkey,
					ValueJSON:  w.Value.json,
					Rev:        rev,
					PrevCid:    existing.Cid,
					Cid:        newCid.String(),
				}).Error; err != nil {
					return fmt.Errorf("failed to save record: %w", err)
				}
				if err := setBlobRefs(tx, spaceURI, repo, w.Collection, rkey,
					w.Value.blobs); err != nil {
					return err
				}
			case WriteDelete:
				if !exists {
					return fmt.Errorf("%s: %w", uri, ErrRecordNotFound)
				}
				if err := tx.Model(&spaceRecord{}).
					Scopes(habitat_syntax.InSpace(spaceURI)).
					Where("repo = ? AND collection = ? AND rkey = ?", repo, w.Collection, rkey).
					Updates(map[string]any{
						"deleted_at": time.Now(),
						"rev":        rev,
						"prev_cid":   existing.Cid,
						"seq":        0,
					}).Error; err != nil {
					return fmt.Errorf("delete record: %w", err)
				}
				h.Remove(spacecommit.RecordElement(w.Collection, rkey, existing.Cid))
				if err := setBlobRefs(tx, spaceURI, repo, w.Collection, rkey, nil); err != nil {
					return err
				}
				results[i] = WriteResult{URI: uri}
			default:
				return fmt.Errorf("unknown write action %q", w.Action)
			}
			changed = true
			headRev = rev
		}
		if !changed {
			return nil
		}
		headHash = h.Sum()
		// The batch is one revision of the space, however many records it wrote.
		if remote {
			// The authority learns of the write from this repo's host, so the
			// announcement commits with the write.
			if err := enqueueRepoUpdate(
				tx, spaceURI, repo, headRev, headHash, time.Now(),
			); err != nil {
				return err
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

// Models returns the GORM models this package persists. Their tables are
// created by db.Migrate.
func Models() []any {
	return []any{
		&space{}, &spaceRecord{}, &spaceRepo{}, &blobRef{}, &deletedSpace{}, &spaceEventSeq{},
		&spaceRemoteRecord{}, &spaceRemoteSync{}, &repoUpdate{},
	}
}
