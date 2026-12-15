package testutil

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"gocloud.dev/blob/memblob"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// NewTestBlobStore returns a spaces.BlobStore backed by an in-memory bucket,
// closed automatically on test cleanup.
func NewTestBlobStore(t *testing.T) spaces.BlobStore {
	t.Helper()
	bucket := memblob.OpenBucket(nil)
	t.Cleanup(func() { _ = bucket.Close() })
	return spaces.NewBlobStore(bucket)
}

type testOptions struct {
	fga       fgastore.Store
	db        *gorm.DB
	local     spaces.LocalIdentities
	events    *spaceevents.Dispatcher
	listeners []func(*spaceevents.Dispatcher)
}

type Option func(*testOptions)

func WithFGA(fga fgastore.Store) Option {
	return func(o *testOptions) {
		o.fga = fga
	}
}

func WithDB(db *gorm.DB) Option {
	return func(o *testOptions) {
		o.db = db
	}
}

// WithEvents sets the dispatcher the store announces its changes on. The
// default is one with no job queue, which only synchronous listeners can
// use; pass one built on a queue to run asynchronous listeners.
func WithEvents(events *spaceevents.Dispatcher) Option {
	return func(o *testOptions) {
		o.events = events
	}
}

// WithListener registers listeners on the store's dispatcher: listen is
// called with it before the store is built. Pass the Listen method of a
// recorder such as [RepoUpdateLog].
func WithListener(listen func(*spaceevents.Dispatcher)) Option {
	return func(o *testOptions) {
		o.listeners = append(o.listeners, listen)
	}
}

// WithLocalIdentities sets the accounts the store treats as hosted here.
func WithLocalIdentities(local spaces.LocalIdentities) Option {
	return func(o *testOptions) {
		o.local = local
	}
}

// RepoUpdate is a notifyRepoUpdate a [RepoUpdateLog] saw was due.
type RepoUpdate struct {
	Space habitat_syntax.SpaceURI
	Repo  syntax.DID
	Rev   syntax.TID
}

// RepoUpdateLog records the writes to spaces hosted elsewhere, each of which
// the space's authority is to be told of, as package repoupdate does. It
// listens synchronously, so it records whether or not the transaction
// commits, and a test needs no job queue.
type RepoUpdateLog struct {
	mu      sync.Mutex
	updates []RepoUpdate
}

// Listen registers l on events.
func (l *RepoUpdateLog) Listen(events *spaceevents.Dispatcher) {
	events.RecordsWritten.Sync(
		func(_ context.Context, _ *gorm.DB, e spaceevents.RecordsWritten) error {
			if !e.AuthorityElsewhere {
				return nil
			}
			l.mu.Lock()
			defer l.mu.Unlock()
			l.updates = append(l.updates, RepoUpdate{Space: e.Space, Repo: e.Repo, Rev: e.Rev})
			return nil
		})
}

// Updates returns the updates seen so far, oldest first.
func (l *RepoUpdateLog) Updates() []RepoUpdate {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.updates)
}

// RemoteSync is a fetch a [RemoteSyncLog] saw was due.
type RemoteSync struct {
	Space habitat_syntax.SpaceURI
	Repo  syntax.DID
}

// RemoteSyncLog records the reports of external writers' heads, each of
// which is followed by a fetch of the writer's records, as package
// remotesync does. It listens synchronously, so it records whether or not
// the transaction commits, and a test needs no job queue.
type RemoteSyncLog struct {
	mu    sync.Mutex
	syncs []RemoteSync
}

// Listen registers l on events.
func (l *RemoteSyncLog) Listen(events *spaceevents.Dispatcher) {
	events.RemoteWriteReported.Sync(
		func(_ context.Context, _ *gorm.DB, e spaceevents.RemoteWriteReported) error {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.syncs = append(l.syncs, RemoteSync{Space: e.Space, Repo: e.Repo})
			return nil
		})
}

// Syncs returns the fetches seen so far, oldest first.
func (l *RemoteSyncLog) Syncs() []RemoteSync {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.syncs)
}

// LocalDIDs is a [spaces.LocalIdentities] that hosts exactly the given
// accounts.
type LocalDIDs []syntax.DID

// LookupDID implements [spaces.LocalIdentities].
func (l LocalDIDs) LookupDID(
	_ context.Context, did syntax.DID,
) (*identity.Identity, error) {
	if slices.Contains(l, did) {
		return &identity.Identity{DID: did}, nil
	}
	return nil, identity.ErrDIDNotFound
}

func NewTestStore(t *testing.T, opts ...Option) *spaces.Store {
	t.Helper()

	fga, err := fgastore.NewMemory(t.Context())
	require.NoError(t, err)

	options := &testOptions{
		fga:   fga,
		db:    db_testutil.NewDB(t, spaces.Models()),
		local: LocalDIDs{},
	}

	for _, o := range opts {
		o(options)
	}
	if options.events == nil {
		options.events = spaceevents.New(nil)
	}
	for _, listen := range options.listeners {
		listen(options.events)
	}

	return spaces.NewStore(options.db, options.local, options.events)
}

// MustMarshalRecord validates and encodes value the way a real PutRecord
// caller must before calling the store's PutRecord.
func MustMarshalRecord(t *testing.T, value any) spaces.MarshaledRecord {
	t.Helper()
	record, err := spaces.MarshalRecord(value)
	require.NoError(t, err)
	return record
}
