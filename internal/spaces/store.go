package spaces

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel"
	"gorm.io/gorm"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var tracer = otel.Tracer("spaces/store")

// LocalIdentities answers whether an identity is hosted by this server, which
// is how the store tells a space it would host from one hosted elsewhere. Hive
// satisfies it: LookupDID returns [identity.ErrDIDNotFound] for an account
// that isn't one of its own.
type LocalIdentities interface {
	LookupDID(ctx context.Context, did syntax.DID) (*identity.Identity, error)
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
	// observer, if set, sees every batch applyWrites applies. See
	// [WriteObserver].
	observer WriteObserver
	// deferred holds the transactions whose notifications are held back.
	// See [Store.DeferNotifications].
	deferred *deferredTxs
}

// NewStore creates a spaces store. notifier may be nil to disable notifyWrite
// delivery. local says which accounts this server hosts: a write to a space
// this store holds no row for is kept here only when the space's authority is
// hosted elsewhere, and repoUpdates then announces it to the authority. It may
// be nil to announce nothing. remoteSyncs fetches the records of external
// writers whose PDS reports a write; nil fetches nothing. opts add what has no
// default, such as a [WriteObserver].
func NewStore(
	db *gorm.DB,
	notifier Notifier,
	local LocalIdentities,
	repoUpdates RepoUpdateQueue,
	remoteSyncs RemoteSyncQueue,
	opts ...StoreOption,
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
	s := &Store{
		db:          db,
		clock:       syntax.NewTIDClock(0),
		notifier:    notifier,
		local:       local,
		repoUpdates: repoUpdates,
		remoteSyncs: remoteSyncs,
		deferred:    &deferredTxs{},
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// WithTx returns a copy of the store scoped to the given transaction, so its
// DB writes participate in a caller-managed transaction. If tx's
// notifications are deferred ([Store.DeferNotifications]), so are the copy's.
// The copy has the store's [WriteObserver].
func (s *Store) WithTx(tx *gorm.DB) *Store {
	notifier := s.notifier
	if held, ok := s.deferred.notifier(tx); ok {
		notifier = held
	}
	return &Store{
		db:          tx,
		clock:       s.clock,
		notifier:    notifier,
		local:       s.local,
		repoUpdates: s.repoUpdates,
		remoteSyncs: s.remoteSyncs,
		observer:    s.observer,
		deferred:    s.deferred,
	}
}

// DeferNotifications holds back every notification raised by a write on tx,
// until end is called: end(ctx, true) sends them in the order they were
// raised, end(ctx, false) drops them. Every store sharing this one's root
// (made from it by WithTx, or the store another component was built with)
// holds them back once bound to tx with [Store.WithTx], so a caller that
// composes other components' writes in its own transaction defers theirs too.
// A write inside a caller-managed transaction otherwise notifies before that
// transaction commits: call end(ctx, true) only after it commits. end must be
// called exactly once, whatever the outcome.
func (s *Store) DeferNotifications(tx *gorm.DB) (end func(ctx context.Context, commit bool)) {
	held := &heldNotifier{}
	key := tx.Statement.ConnPool
	s.deferred.put(key, held)
	to := s.notifier
	return func(ctx context.Context, commit bool) {
		s.deferred.remove(key)
		if !commit {
			return
		}
		for _, n := range held.take() {
			n(ctx, to)
		}
	}
}

// deferredTxs maps each transaction whose notifications are held back, by its
// connection, to the notifier holding them. Every copy of a store shares one.
type deferredTxs struct {
	mu   sync.Mutex
	held map[gorm.ConnPool]*heldNotifier
}

func (d *deferredTxs) put(key gorm.ConnPool, h *heldNotifier) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.held == nil {
		d.held = make(map[gorm.ConnPool]*heldNotifier)
	}
	d.held[key] = h
}

func (d *deferredTxs) remove(key gorm.ConnPool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.held, key)
}

// notifier returns the notifier holding tx's notifications, if any.
func (d *deferredTxs) notifier(tx *gorm.DB) (*heldNotifier, bool) {
	if d == nil || tx == nil || tx.Statement == nil || tx.Statement.ConnPool == nil {
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	h, ok := d.held[tx.Statement.ConnPool]
	return h, ok
}

// heldNotifier is a [Notifier] that keeps what it is told, to replay later.
type heldNotifier struct {
	mu    sync.Mutex
	calls []func(ctx context.Context, to Notifier)
}

func (h *heldNotifier) hold(call func(ctx context.Context, to Notifier)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call)
}

func (h *heldNotifier) take() []func(ctx context.Context, to Notifier) {
	h.mu.Lock()
	defer h.mu.Unlock()
	calls := h.calls
	h.calls = nil
	return calls
}

func (h *heldNotifier) NotifyWrite(
	_ context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	rev syntax.TID,
	hash []byte,
	spaceRev syntax.TID,
	prevSpaceRev syntax.TID,
) {
	h.hold(func(ctx context.Context, to Notifier) {
		to.NotifyWrite(ctx, space, repo, rev, hash, spaceRev, prevSpaceRev)
	})
}

func (h *heldNotifier) NotifyWriterRemoved(
	_ context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	spaceRev syntax.TID,
	prevSpaceRev syntax.TID,
) {
	h.hold(func(ctx context.Context, to Notifier) {
		to.NotifyWriterRemoved(ctx, space, repo, spaceRev, prevSpaceRev)
	})
}

func (h *heldNotifier) NotifySpaceDeleted(_ context.Context, space habitat_syntax.SpaceURI) {
	h.hold(func(ctx context.Context, to Notifier) {
		to.NotifySpaceDeleted(ctx, space)
	})
}

// LockRepo takes, in the transaction the store is bound to by
// [Store.WithTx], the lock every batch applied to repo in space holds: until
// that transaction ends, no write to the repo commits, and none is in
// flight. A caller that reads the repo's records and writes what it derives
// from them in one transaction takes it first, so no write lands between its
// read and its commit. It is a no-op outside Postgres.
func (s *Store) LockRepo(
	ctx context.Context, space habitat_syntax.SpaceURI, repo syntax.DID,
) error {
	return lockRepo(s.db.WithContext(ctx), space, repo)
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

// Models returns the GORM models this package persists. Their tables are
// created by db.Migrate.
func Models() []any {
	return []any{
		&space{},
		&spaceRecord{},
		&spaceRepo{},
		&spaceRepoHead{},
		&spaceOp{},
		&blobRef{},
		&deletedSpace{},
		&spaceEventSeq{},
		&spaceEvent{},
		&spaceRemoteRecord{},
		&spaceRemoteSync{},
	}
}
