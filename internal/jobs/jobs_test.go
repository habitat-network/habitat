package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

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

func TestNamedQueueSQLite(t *testing.T) {
	testNamedQueue(t, testutil.NewDB(t))
}

func TestNamedQueuePostgres(t *testing.T) {
	testNamedQueue(t, keyvaltest.NewDB(t))
}

// testNamedQueue checks that a job inserted on a queue added with WithQueue is
// worked.
func testNamedQueue(t *testing.T, gdb *gorm.DB) {
	ctx := t.Context()
	require.NoError(t, Migrate(ctx, gdb))

	worker := &pingWorker{worked: make(chan string, 10)}
	q, err := New(gdb, WithPollInterval(200*time.Millisecond), WithQueue("side", 1))
	require.NoError(t, err)
	AddWorker(q, worker)
	runQueue(t, q)

	_, err = q.Insert(ctx, pingArgs{Name: "side job"}, &river.InsertOpts{Queue: "side"})
	require.NoError(t, err)

	select {
	case name := <-worker.worked:
		require.Equal(t, "side job", name)
	case <-time.After(5 * time.Second):
		t.Fatal("job on the named queue was not worked")
	}
}

func TestPeriodicSQLite(t *testing.T) {
	testPeriodic(t, testutil.NewDB(t))
}

func TestPeriodicPostgres(t *testing.T) {
	testPeriodic(t, keyvaltest.NewDB(t))
}

// testPeriodic checks that a WithPeriodic job runs on start and again every
// interval.
func testPeriodic(t *testing.T, gdb *gorm.DB) {
	ctx := t.Context()
	require.NoError(t, Migrate(ctx, gdb))

	worker := &pingWorker{worked: make(chan string, 100)}
	q, err := New(
		gdb,
		WithPollInterval(100*time.Millisecond),
		WithPeriodic(200*time.Millisecond, func() river.JobArgs {
			return pingArgs{Name: "tick"}
		}, nil),
	)
	require.NoError(t, err)
	AddWorker(q, worker)
	runQueue(t, q)

	deadline := time.After(5 * time.Second)
	for range 2 {
		select {
		case name := <-worker.worked:
			require.Equal(t, "tick", name)
		case <-deadline:
			t.Fatal("periodic job did not run twice")
		}
	}
}

// runQueue runs q until the test ends.
func runQueue(t *testing.T, q *Queue) {
	t.Helper()
	runCtx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- q.Run(runCtx) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}

func TestWithRescueStuckJobsAfter(t *testing.T) {
	// River refuses a rescue delay shorter than its job timeout; a longer one
	// is accepted, and the largest of several wins.
	_, err := New(testutil.NewDB(t),
		WithRescueStuckJobsAfter(3*time.Hour), WithRescueStuckJobsAfter(time.Hour))
	require.NoError(t, err)
}
