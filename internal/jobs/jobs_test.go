package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
)

type pingArgs struct {
	Name string `json:"name"`
}

func (pingArgs) Kind() string { return "jobs_test_ping" }

// pingWorker reports the name of each job it works on worked.
type pingWorker struct {
	river.WorkerDefaults[pingArgs]
	worked chan string
}

func (w *pingWorker) Work(_ context.Context, job *river.Job[pingArgs]) error {
	w.worked <- job.Args.Name
	return nil
}

func TestQueueSQLite(t *testing.T) {
	testQueue(t, testutil.NewDB(t))
}

func TestQueuePostgres(t *testing.T) {
	testQueue(t, keyvaltest.NewDB(t))
}

// testQueue checks that a job inserted in a GORM transaction is worked once
// the transaction commits, and never if it rolls back.
func testQueue(t *testing.T, gdb *gorm.DB) {
	ctx := t.Context()
	require.NoError(t, Migrate(ctx, gdb))
	// Migrating again is a no-op.
	require.NoError(t, Migrate(ctx, gdb))

	worker := &pingWorker{worked: make(chan string, 10)}
	q, err := New(gdb, WithPollInterval(200*time.Millisecond))
	require.NoError(t, err)
	AddWorker(q, worker)

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- q.Run(runCtx) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-done, context.Canceled)
	})

	err = gdb.Transaction(func(tx *gorm.DB) error {
		_, err := q.InsertTx(ctx, tx, pingArgs{Name: "rolled back"}, nil)
		require.NoError(t, err)
		return gorm.ErrInvalidTransaction
	})
	require.ErrorIs(t, err, gorm.ErrInvalidTransaction)

	require.NoError(t, gdb.Transaction(func(tx *gorm.DB) error {
		_, err := q.InsertTx(ctx, tx, pingArgs{Name: "committed"}, nil)
		return err
	}))

	select {
	case name := <-worker.worked:
		require.Equal(t, "committed", name)
	case <-time.After(10 * time.Second):
		t.Fatal("committed job was not worked")
	}
	// The rolled back job was never inserted.
	jobs, err := q.Client().JobList(ctx, river.NewJobListParams())
	require.NoError(t, err)
	require.Len(t, jobs.Jobs, 1)
}

func TestInsertTxOutsideTransaction(t *testing.T) {
	gdb := testutil.NewDB(t)
	require.NoError(t, Migrate(t.Context(), gdb))
	q, err := New(gdb)
	require.NoError(t, err)
	AddWorker(q, &pingWorker{})
	_, err = q.InsertTx(t.Context(), gdb, pingArgs{}, nil)
	require.Error(t, err)
}

func TestInsertTxUnknownKind(t *testing.T) {
	gdb := testutil.NewDB(t)
	require.NoError(t, Migrate(t.Context(), gdb))
	q, err := New(gdb)
	require.NoError(t, err)
	err = gdb.Transaction(func(tx *gorm.DB) error {
		_, err := q.InsertTx(t.Context(), tx, pingArgs{}, nil)
		return err
	})
	require.Error(t, err, "a job without a registered worker is refused")
}

func TestRunWithoutWorkersWaits(t *testing.T) {
	q, err := New(testutil.NewDB(t))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, q.Run(ctx), context.Canceled)
}

// With connections to LISTEN on, a job inserted in a transaction starts when
// the transaction commits, not at the queue's next poll.
func TestQueuePostgresTxInsertStartsWithoutPoll(t *testing.T) {
	gdb, url := keyvaltest.NewDBWithURL(t)
	ctx := t.Context()
	require.NoError(t, Migrate(ctx, gdb))
	listen, err := db.ListenPool(ctx, url)
	require.NoError(t, err)
	t.Cleanup(listen.Close)

	worker := &pingWorker{worked: make(chan string, 2)}
	// A poll that would not come within the test.
	q, err := New(gdb, WithPollInterval(time.Hour), WithListenPool(listen))
	require.NoError(t, err)
	AddWorker(q, worker)
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- q.Run(runCtx) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-done, context.Canceled)
	})
	// Insert only once the queue listens.
	require.Eventually(t, func() bool {
		var listening int64
		err := gdb.Raw(
			`SELECT count(*) FROM pg_stat_activity
			 WHERE datname = current_database() AND query ILIKE 'LISTEN%'`,
		).Scan(&listening).Error
		return err == nil && listening > 0
	}, 10*time.Second, 20*time.Millisecond)

	insert := func(from *Queue, name string) {
		require.NoError(t, gdb.Transaction(func(tx *gorm.DB) error {
			_, err := from.InsertTx(ctx, tx, pingArgs{Name: name}, nil)
			return err
		}))
		select {
		case worked := <-worker.worked:
			require.Equal(t, name, worked)
		case <-time.After(10 * time.Second):
			t.Fatalf("job %q waited for a poll", name)
		}
	}
	// The first job may still be found by the fetch the queue makes as it
	// starts. Once it has been worked that fetch is over, so the second can
	// only be started by its notification.
	insert(q, "first")
	// A queue announces at most one insert per River's fetch cooldown
	// (100ms), so the second comes from another queue, as from another pear
	// instance, whose first announcement is not held back.
	other, err := New(gdb, WithPollInterval(time.Hour), WithListenPool(listen))
	require.NoError(t, err)
	AddWorker(other, &pingWorker{})
	insert(other, "listened")
}

// A periodic job is inserted every interval by the queue that leads, and not
// when the queue starts.
func TestWithPeriodicJob(t *testing.T) {
	gdb := testutil.NewDB(t)
	ctx := t.Context()
	require.NoError(t, Migrate(ctx, gdb))

	const interval = 2 * time.Second
	worker := &pingWorker{worked: make(chan string, 10)}
	q, err := New(gdb,
		WithPollInterval(100*time.Millisecond),
		WithPeriodicJob(interval, func() river.JobArgs { return pingArgs{Name: "tick"} }),
	)
	require.NoError(t, err)
	AddWorker(q, worker)

	start := time.Now()
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- q.Run(runCtx) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-done, context.Canceled)
	})

	for range 2 {
		select {
		case name := <-worker.worked:
			require.Equal(t, "tick", name)
			require.GreaterOrEqual(t, time.Since(start), interval, "not run on start")
		case <-time.After(30 * time.Second):
			t.Fatal("periodic job was not worked")
		}
	}
}

type otherArgs struct{}

func (otherArgs) Kind() string { return "jobs_test_other" }

type otherWorker struct {
	river.WorkerDefaults[otherArgs]
	worked chan struct{}
}

func (w *otherWorker) Work(context.Context, *river.Job[otherArgs]) error {
	w.worked <- struct{}{}
	return nil
}

// A periodic job on start is inserted when the queue starts leading, and
// once per period however often the queue restarts.
func TestWithPeriodicJobOnStart(t *testing.T) {
	gdb := testutil.NewDB(t)
	ctx := t.Context()
	require.NoError(t, Migrate(ctx, gdb))

	ping := &pingWorker{worked: make(chan string, 10)}
	other := &otherWorker{worked: make(chan struct{}, 10)}
	run := func(withOther bool) (stop func()) {
		opts := []Option{
			WithPollInterval(100 * time.Millisecond),
			WithPeriodicJobOnStart(time.Hour, func() river.JobArgs {
				return pingArgs{Name: "daily"}
			}),
		}
		if withOther {
			opts = append(opts,
				WithPeriodicJobOnStart(time.Hour, func() river.JobArgs { return otherArgs{} }))
		}
		q, err := New(gdb, opts...)
		require.NoError(t, err)
		AddWorker(q, ping)
		AddWorker(q, other)
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- q.Run(runCtx) }()
		return func() {
			cancel()
			require.ErrorIs(t, <-done, context.Canceled)
		}
	}

	stop := run(false)
	select {
	case name := <-ping.worked:
		require.Equal(t, "daily", name)
	case <-time.After(30 * time.Second):
		t.Fatal("periodic job was not run on start")
	}
	stop()

	// A restart within the period. Its start pass inserts both jobs at
	// once, so once the other job has run, the ping job was considered too,
	// and deduplicated.
	t.Cleanup(run(true))
	select {
	case <-other.worked:
	case <-time.After(30 * time.Second):
		t.Fatal("periodic job was not run on start")
	}
	var pings int64
	require.NoError(t, gdb.Table("river_job").
		Where("kind = ?", pingArgs{}.Kind()).Count(&pings).Error)
	require.EqualValues(t, 1, pings)
	require.Empty(t, ping.worked)
}
