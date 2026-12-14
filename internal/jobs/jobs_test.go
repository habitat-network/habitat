package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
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

	// Generous: a loaded CI machine has missed a 5 s deadline on SQLite.
	deadline := time.After(30 * time.Second)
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

func TestWithRescueStuckJobsAfterSQLite(t *testing.T) {
	testRescueStuckJobsAfter(t, testutil.NewDB(t))
}

func TestWithRescueStuckJobsAfterPostgres(t *testing.T) {
	testRescueStuckJobsAfter(t, keyvaltest.NewDB(t))
}

// testRescueStuckJobsAfter checks that River's rescuer uses the delay
// WithRescueStuckJobsAfter sets, the largest of several: of two jobs left
// running by a worker that died, it rescues the one stuck past three hours
// and leaves the one stuck for two, which River's default of an hour would
// rescue too.
func testRescueStuckJobsAfter(t *testing.T, gdb *gorm.DB) {
	ctx := t.Context()
	require.NoError(t, Migrate(ctx, gdb))
	worker := &pingWorker{worked: make(chan string, 10)}
	q, err := New(gdb, WithPollInterval(100*time.Millisecond),
		WithRescueStuckJobsAfter(3*time.Hour), WithRescueStuckJobsAfter(time.Hour))
	require.NoError(t, err)
	AddWorker(q, worker)

	stuck := func(name string, since time.Duration) int64 {
		res, err := q.Insert(ctx, pingArgs{Name: name}, nil)
		require.NoError(t, err)
		at := time.Now().Add(-since)
		_, err = q.Client().Driver().GetExecutor().JobUpdateFull(ctx,
			&riverdriver.JobUpdateFullParams{
				ID:              res.Job.ID,
				StateDoUpdate:   true,
				State:           rivertype.JobStateRunning,
				AttemptDoUpdate: true, Attempt: 1,
				AttemptedAtDoUpdate: true, AttemptedAt: &at,
			})
		require.NoError(t, err)
		return res.Job.ID
	}
	long := stuck("stuck four hours", 4*time.Hour)
	short := stuck("stuck two hours", 2*time.Hour)
	runQueue(t, q)

	// The rescuer runs once its client leads, then every 30 seconds: one run
	// looks at both jobs.
	// The condition runs on another goroutine, where require must not stop
	// the test: it keeps the last error to report instead.
	var lastErr atomic.Pointer[error]
	rescued := assert.Eventually(t, func() bool {
		job, err := q.Client().JobGet(ctx, long)
		if err != nil {
			lastErr.Store(&err)
			return false
		}
		return job.State != rivertype.JobStateRunning
	}, 20*time.Second, 50*time.Millisecond, "the job stuck past the delay is rescued")
	if !rescued {
		if err := lastErr.Load(); err != nil {
			t.Fatalf("reading the stuck job: %v", *err)
		}
		t.FailNow()
	}
	job, err := q.Client().JobGet(ctx, short)
	require.NoError(t, err)
	require.Equal(t, rivertype.JobStateRunning, job.State,
		"a job running for less than the delay is left to its worker")
}
