package spaceevents_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/jobs/jobstest"
	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const space = habitat_syntax.SpaceURI("ats://did:plc:org/network.habitat.group/main")

var errListener = errors.New("listener failed")

// calls records what listeners were called with, from any goroutine.
type calls[E any] struct {
	mu   sync.Mutex
	seen []E
}

func (c *calls[E]) add(e E) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, e)
}

func (c *calls[E]) all() []E {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]E(nil), c.seen...)
}

// newQueue returns a database with River's tables and a queue on it. The
// test starts the queue with jobstest.Run once its listeners are registered.
func newQueue(t *testing.T) (*gorm.DB, *jobs.Queue) {
	t.Helper()
	db := testutil.NewDB(t)
	require.NoError(t, jobs.Migrate(t.Context(), db))
	q, err := jobs.New(db, jobs.WithPollInterval(100*time.Millisecond))
	require.NoError(t, err)
	return db, q
}

// visibleJobs counts the jobs a queue could work: those committed to db.
func visibleJobs(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	require.NoError(t, db.Table("river_job").Count(&count).Error)
	return count
}

func emitCommitted(t *testing.T, db *gorm.DB, d *spaceevents.Dispatcher) {
	t.Helper()
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		return d.SpaceDeleted.Emit(t.Context(), tx, spaceevents.SpaceDeleted{Space: space})
	}))
}

func TestTopicSyncRunsInOrder(t *testing.T) {
	db := testutil.NewDB(t)
	d := spaceevents.New(nil)
	var order []string
	for _, name := range []string{"a", "b", "c"} {
		d.SpaceDeleted.Sync(func(_ context.Context, tx *gorm.DB, e spaceevents.SpaceDeleted) error {
			require.NotNil(t, tx)
			require.Equal(t, space, e.Space)
			order = append(order, name)
			return nil
		})
	}
	emitCommitted(t, db, d)
	require.Equal(t, []string{"a", "b", "c"}, order)
}

func TestTopicSyncErrorStopsAndIsReturned(t *testing.T) {
	db, q := newQueue(t)
	d := spaceevents.New(q)
	var order []string
	async := &calls[spaceevents.SpaceDeleted]{}
	d.SpaceDeleted.Sync(func(context.Context, *gorm.DB, spaceevents.SpaceDeleted) error {
		order = append(order, "a")
		return nil
	})
	d.SpaceDeleted.Sync(func(context.Context, *gorm.DB, spaceevents.SpaceDeleted) error {
		order = append(order, "b")
		return errListener
	})
	d.SpaceDeleted.Sync(func(context.Context, *gorm.DB, spaceevents.SpaceDeleted) error {
		order = append(order, "c")
		return nil
	})
	d.SpaceDeleted.Async("test", func(_ context.Context, e spaceevents.SpaceDeleted) error {
		async.add(e)
		return nil
	})
	jobstest.Run(t, q)

	// The error is returned without the transaction failing for it, so a
	// dispatch job inserted despite the error would commit and be seen.
	var emitErr error
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		emitErr = d.SpaceDeleted.Emit(t.Context(), tx, spaceevents.SpaceDeleted{Space: space})
		return nil
	}))
	require.ErrorIs(t, emitErr, errListener)
	require.Equal(t, []string{"a", "b"}, order)
	jobstest.Drain(t, q)
	require.Empty(t, async.all())
}

func TestTopicAsyncRunsAfterCommitOnly(t *testing.T) {
	db, q := newQueue(t)
	d := spaceevents.New(q)
	async := &calls[spaceevents.SpaceDeleted]{}
	d.SpaceDeleted.Async("test", func(_ context.Context, e spaceevents.SpaceDeleted) error {
		async.add(e)
		return nil
	})
	jobstest.Run(t, q)

	tx := db.Begin()
	require.NoError(t, tx.Error)
	require.NoError(t, d.SpaceDeleted.Emit(t.Context(), tx, spaceevents.SpaceDeleted{Space: space}))
	require.Zero(t, visibleJobs(t, db), "the dispatch job is visible before the commit")
	require.Empty(t, async.all())

	require.NoError(t, tx.Commit().Error)
	jobstest.Drain(t, q)
	require.Equal(t, []spaceevents.SpaceDeleted{{Space: space}}, async.all())
}

func TestTopicRollbackLeavesNoJob(t *testing.T) {
	db, q := newQueue(t)
	d := spaceevents.New(q)
	async := &calls[spaceevents.SpaceDeleted]{}
	d.SpaceDeleted.Async("test", func(_ context.Context, e spaceevents.SpaceDeleted) error {
		async.add(e)
		return nil
	})
	jobstest.Run(t, q)

	err := db.Transaction(func(tx *gorm.DB) error {
		require.NoError(t,
			d.SpaceDeleted.Emit(t.Context(), tx, spaceevents.SpaceDeleted{Space: space}))
		return errListener
	})
	require.ErrorIs(t, err, errListener)
	require.Zero(t, visibleJobs(t, db))
	jobstest.Drain(t, q)
	require.Empty(t, async.all())
}

func TestTopicAsyncWaitsForOuterCommit(t *testing.T) {
	db, q := newQueue(t)
	d := spaceevents.New(q)
	async := &calls[spaceevents.SpaceDeleted]{}
	d.SpaceDeleted.Async("test", func(_ context.Context, e spaceevents.SpaceDeleted) error {
		async.add(e)
		return nil
	})
	jobstest.Run(t, q)

	outer := db.Begin()
	require.NoError(t, outer.Error)
	// The emitter's own transaction is nested in its caller's, as a store
	// method's is when it runs on a WithTx copy.
	require.NoError(t, outer.Transaction(func(tx *gorm.DB) error {
		return d.SpaceDeleted.Emit(t.Context(), tx, spaceevents.SpaceDeleted{Space: space})
	}))
	require.Zero(t, visibleJobs(t, db), "the dispatch job is visible before the caller commits")
	require.Empty(t, async.all())

	require.NoError(t, outer.Commit().Error)
	jobstest.Drain(t, q)
	require.Len(t, async.all(), 1)
}

func TestTopicNoAsyncListenersInsertsNoJob(t *testing.T) {
	db, q := newQueue(t)
	d := spaceevents.New(q)
	d.SpaceDeleted.Sync(func(context.Context, *gorm.DB, spaceevents.SpaceDeleted) error {
		return nil
	})
	emitCommitted(t, db, d)

	require.Zero(t, visibleJobs(t, db))
}

func TestTopicAsyncWithoutQueueIsAnError(t *testing.T) {
	db := testutil.NewDB(t)
	d := spaceevents.New(nil)
	d.SpaceDeleted.Async("test", func(context.Context, spaceevents.SpaceDeleted) error {
		return nil
	})
	err := db.Transaction(func(tx *gorm.DB) error {
		return d.SpaceDeleted.Emit(t.Context(), tx, spaceevents.SpaceDeleted{Space: space})
	})
	require.ErrorIs(t, err, spaceevents.ErrNoQueue)
}

func TestTopicAsyncErrorRetriesOnlyTheFailedListener(t *testing.T) {
	db, q := newQueue(t)
	d := spaceevents.New(q)
	first := &calls[spaceevents.SpaceDeleted]{}
	second := &calls[spaceevents.SpaceDeleted]{}
	d.SpaceDeleted.Async("first", func(_ context.Context, e spaceevents.SpaceDeleted) error {
		first.add(e)
		return nil
	})
	d.SpaceDeleted.Async("second", func(_ context.Context, e spaceevents.SpaceDeleted) error {
		second.add(e)
		if len(second.all()) < 3 {
			return errListener
		}
		return nil
	})
	jobstest.Run(t, q)

	emitCommitted(t, db, d)
	jobstest.Drain(t, q)
	require.Len(t, first.all(), 1, "a listener that succeeded is not run again")
	require.Len(t, second.all(), 3, "the one that failed is retried until it succeeds")
	require.Equal(t, spaceevents.SpaceDeleted{Space: space}, second.all()[2])
}

func TestDispatchUnknownListenerFails(t *testing.T) {
	d := spaceevents.New(nil)
	err := d.Dispatch(t.Context(), spaceevents.DispatchArgs{
		Topic: "space_deleted", Listener: "from_a_later_release", Event: []byte(`{}`),
	})
	require.ErrorIs(t, err, spaceevents.ErrUnknownListener)
}

func TestTopicRecordsNotSerialised(t *testing.T) {
	db, q := newQueue(t)
	d := spaceevents.New(q)
	clock := syntax.NewTIDClock(0)
	sent := spaceevents.RecordsWritten{
		Space:              space,
		Repo:               "did:plc:alice",
		Rev:                clock.Next(),
		Hash:               []byte{1, 2},
		SpaceRev:           clock.Next(),
		PrevSpaceRev:       clock.Next(),
		AuthorityElsewhere: true,
		Records: []spaceevents.RecordRef{
			{Collection: syntax.NSID("network.habitat.note"), Rkey: "k1"},
		},
	}
	inTx := &calls[spaceevents.RecordsWritten]{}
	async := &calls[spaceevents.RecordsWritten]{}
	d.RecordsWritten.Sync(func(_ context.Context, _ *gorm.DB, e spaceevents.RecordsWritten) error {
		inTx.add(e)
		return nil
	})
	d.RecordsWritten.Async("test", func(_ context.Context, e spaceevents.RecordsWritten) error {
		async.add(e)
		return nil
	})
	jobstest.Run(t, q)

	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		return d.RecordsWritten.Emit(t.Context(), tx, sent)
	}))
	jobstest.Drain(t, q)

	require.Equal(t, []spaceevents.RecordsWritten{sent}, inTx.all())
	want := sent
	want.Records = nil
	require.Equal(t, []spaceevents.RecordsWritten{want}, async.all())
}

func TestDispatchUnknownTopicFails(t *testing.T) {
	d := spaceevents.New(nil)
	err := d.Dispatch(t.Context(), spaceevents.DispatchArgs{Topic: "from_a_later_release"})
	require.ErrorIs(t, err, spaceevents.ErrUnknownTopic)
}

func TestDispatchTopicNamesAreStable(t *testing.T) {
	// Topic names are stored in job rows: a rename strands the jobs of the
	// release before it.
	d := spaceevents.New(nil)
	for _, name := range []string{
		"space_created", "policy_changed", "space_deleted", "records_written",
		"remote_write_reported", "remote_records_synced", "writer_removed", "access_changed",
	} {
		err := d.Dispatch(t.Context(), spaceevents.DispatchArgs{Topic: name, Event: []byte(`{}`)})
		require.NoError(t, err, name)
	}
}
