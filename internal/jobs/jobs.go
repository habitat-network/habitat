// Package jobs runs pear's background work as durable jobs, with River
// (https://riverqueue.com). Jobs live in pear's own database, Postgres or
// SQLite, so a job inserted with [Queue.InsertTx] commits or rolls back with
// the write that caused it, and River retries, snoozes and schedules it from
// there.
//
// To add a job, define its args (a river.JobArgs) and a river.Worker for them,
// and register the worker with [WithWorker] where pear builds its [Queue].
// River's own tables are created by [Migrate], which pear's migrations run.
//
// River's SQLite support is experimental upstream; pear uses it for local
// development and tests, and Postgres in production.
package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db"
)

// stopTimeout is how long [Queue.Run] lets running jobs finish when it stops
// before cancelling them.
const stopTimeout = 10 * time.Second

// defaultMaxWorkers is how many jobs of the default queue run at once.
const defaultMaxWorkers = 50

// Queue inserts jobs into pear's database and, through [Queue.Run], works
// them.
type Queue struct {
	client *river.Client[*sql.Tx]
	// working is whether any worker is registered: River can't start a client
	// with none, so Run then has nothing to do.
	working bool
}

type config struct {
	workers      *river.Workers
	workerCount  int
	pollInterval time.Duration
	logger       *slog.Logger
}

// Option configures a [Queue].
type Option func(*config)

// WithWorker registers w to work jobs of its args' kind. A job can only be
// inserted once its worker is registered.
func WithWorker[T river.JobArgs](w river.Worker[T]) Option {
	return func(c *config) {
		river.AddWorker(c.workers, w)
		c.workerCount++
	}
}

// WithPollInterval sets how often the queue looks for new jobs. Neither
// driver pear uses gets Postgres LISTEN, so this bounds how long an inserted
// job waits to start.
func WithPollInterval(d time.Duration) Option {
	return func(c *config) { c.pollInterval = d }
}

// WithLogger sets the logger River reports to. The default is slog.Default
// at the time [New] is called.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) { c.logger = l }
}

// New returns a Queue on gdb's database. Nothing is worked until [Queue.Run].
func New(gdb *gorm.DB, opts ...Option) (*Queue, error) {
	cfg := config{workers: river.NewWorkers(), logger: slog.Default()}
	for _, opt := range opts {
		opt(&cfg)
	}
	driver, err := newDriver(gdb)
	if err != nil {
		return nil, err
	}
	riverCfg := &river.Config{
		Logger:            cfg.logger,
		FetchPollInterval: cfg.pollInterval,
	}
	// Without workers the client only inserts, and River refuses Queues.
	if cfg.workerCount > 0 {
		riverCfg.Workers = cfg.workers
		riverCfg.Queues = map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: defaultMaxWorkers},
		}
	}
	client, err := river.NewClient(driver, riverCfg)
	if err != nil {
		return nil, fmt.Errorf("create river client: %w", err)
	}
	return &Queue{client: client, working: cfg.workerCount > 0}, nil
}

// Client returns the underlying River client, for what Queue doesn't wrap,
// such as subscribing to job events or cancelling a job.
func (q *Queue) Client() *river.Client[*sql.Tx] { return q.client }

// Insert inserts a job outside any transaction.
func (q *Queue) Insert(
	ctx context.Context,
	args river.JobArgs,
	opts *river.InsertOpts,
) (*rivertype.JobInsertResult, error) {
	return q.client.Insert(ctx, args, opts)
}

// InsertTx inserts a job in tx, a GORM transaction on the queue's database,
// so the job is only worked if tx commits.
func (q *Queue) InsertTx(
	ctx context.Context,
	tx *gorm.DB,
	args river.JobArgs,
	opts *river.InsertOpts,
) (*rivertype.JobInsertResult, error) {
	sqlTx, err := SQLTx(tx)
	if err != nil {
		return nil, err
	}
	return q.client.InsertTx(ctx, sqlTx, args, opts)
}

// Run works jobs until ctx ends, then stops, letting running jobs finish for
// a few seconds before cancelling them. With no workers registered it only
// waits for ctx.
func (q *Queue) Run(ctx context.Context) error {
	if !q.working {
		<-ctx.Done()
		return context.Cause(ctx)
	}
	if err := q.client.Start(ctx); err != nil {
		return fmt.Errorf("start job queue: %w", err)
	}
	<-ctx.Done()
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := q.client.Stop(stopCtx); err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("stop job queue: %w", err)
		}
		if err := q.client.StopAndCancel(context.WithoutCancel(ctx)); err != nil {
			return fmt.Errorf("cancel job queue: %w", err)
		}
	}
	return context.Cause(ctx)
}

// Migrate brings River's tables in gdb's database up to the version of River
// pear is built with. River versions its schema itself, in its own
// river_migration table, apart from pear's goose migrations.
func Migrate(ctx context.Context, gdb *gorm.DB) error {
	driver, err := newDriver(gdb)
	if err != nil {
		return err
	}
	migrator, err := rivermigrate.New(driver, &rivermigrate.Config{Logger: slog.Default()})
	if err != nil {
		return fmt.Errorf("create river migrator: %w", err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("migrate river: %w", err)
	}
	return nil
}

// SQLTx returns the database/sql transaction a GORM transaction runs on, as
// River's drivers take it. It fails if tx is not in a transaction.
func SQLTx(tx *gorm.DB) (*sql.Tx, error) {
	sqlTx, ok := tx.Statement.ConnPool.(*sql.Tx)
	if !ok {
		return nil, errors.New("jobs: not in a transaction")
	}
	return sqlTx, nil
}

// newDriver returns the River driver for gdb's dialect, on gdb's pool.
func newDriver(gdb *gorm.DB) (riverdriver.Driver[*sql.Tx], error) {
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, fmt.Errorf("jobs: database handle: %w", err)
	}
	switch db.DialectOf(gdb) {
	case db.Postgres:
		return riverdatabasesql.New(sqlDB), nil
	case db.Sqlite:
		return riversqlite.New(sqlDB), nil
	default:
		return nil, fmt.Errorf("jobs: unsupported dialect %q", gdb.Name())
	}
}
