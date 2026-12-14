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
	"github.com/habitat-network/habitat/internal/notify/testutil"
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
	fga         fgastore.Store
	db          *gorm.DB
	notifier    spaces.Notifier
	local       spaces.LocalIdentities
	repoUpdates spaces.RepoUpdateQueue
	remoteSyncs spaces.RemoteSyncQueue
	observer    spaces.WriteObserver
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

func WithNotifier(notifier spaces.Notifier) Option {
	return func(o *testOptions) {
		o.notifier = notifier
	}
}

// WithLocalIdentities sets the accounts the store treats as hosted here.
func WithLocalIdentities(local spaces.LocalIdentities) Option {
	return func(o *testOptions) {
		o.local = local
	}
}

// WithRepoUpdates sets where the store queues notifyRepoUpdate for writes to
// spaces hosted elsewhere. The default drops them.
func WithRepoUpdates(q spaces.RepoUpdateQueue) Option {
	return func(o *testOptions) {
		o.repoUpdates = q
	}
}

// WithRemoteSyncs sets where the store queues fetches of external writers'
// records. The default fetches nothing.
func WithRemoteSyncs(q spaces.RemoteSyncQueue) Option {
	return func(o *testOptions) {
		o.remoteSyncs = q
	}
}

// WithWriteObserver has the store call o for every batch it applies, inside
// the batch's transaction. The default observes nothing.
func WithWriteObserver(o spaces.WriteObserver) Option {
	return func(o2 *testOptions) {
		o2.observer = o
	}
}

// RepoUpdate is a notifyRepoUpdate a [RepoUpdateLog] was asked to queue.
type RepoUpdate struct {
	Space habitat_syntax.SpaceURI
	Repo  syntax.DID
	Rev   syntax.TID
}

// RepoUpdateLog is a [spaces.RepoUpdateQueue] that records what it is asked
// to queue, whether or not the transaction commits.
type RepoUpdateLog struct {
	mu      sync.Mutex
	updates []RepoUpdate
}

// QueueRepoUpdate implements [spaces.RepoUpdateQueue].
func (l *RepoUpdateLog) QueueRepoUpdate(
	_ context.Context,
	_ *gorm.DB,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	rev syntax.TID,
) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.updates = append(l.updates, RepoUpdate{Space: space, Repo: repo, Rev: rev})
	return nil
}

// Updates returns the updates queued so far, oldest first.
func (l *RepoUpdateLog) Updates() []RepoUpdate {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.updates)
}

// RemoteSync is a fetch a [RemoteSyncLog] was asked to queue.
type RemoteSync struct {
	Space habitat_syntax.SpaceURI
	Repo  syntax.DID
}

// RemoteSyncLog is a [spaces.RemoteSyncQueue] that records what it is asked
// to queue, whether or not the transaction commits.
type RemoteSyncLog struct {
	mu    sync.Mutex
	syncs []RemoteSync
}

// QueueRemoteSync implements [spaces.RemoteSyncQueue].
func (l *RemoteSyncLog) QueueRemoteSync(
	_ context.Context,
	_ *gorm.DB,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.syncs = append(l.syncs, RemoteSync{Space: space, Repo: repo})
	return nil
}

// Syncs returns the fetches queued so far, oldest first.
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
		fga:      fga,
		db:       db_testutil.NewDB(t, spaces.Models()),
		notifier: &testutil.TestNotifier{},
		local:    LocalDIDs{},
	}

	for _, o := range opts {
		o(options)
	}

	var storeOpts []spaces.StoreOption
	if options.observer != nil {
		storeOpts = append(storeOpts, spaces.WithWriteObserver(options.observer))
	}
	return spaces.NewStore(options.db, options.notifier, options.local, options.repoUpdates,
		options.remoteSyncs, storeOpts...,
	)
}

// MustMarshalRecord validates and encodes value the way a real PutRecord
// caller must before calling the store's PutRecord.
func MustMarshalRecord(t *testing.T, value any) spaces.MarshaledRecord {
	t.Helper()
	record, err := spaces.MarshalRecord(value)
	require.NoError(t, err)
	return record
}
