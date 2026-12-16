// Package jobs runs pear's background work as durable jobs, with River
// (https://riverqueue.com). Jobs live in pear's own database, Postgres or
// SQLite, so a job inserted with [Queue.InsertTx] commits or rolls back with
// the write that caused it, and River retries, snoozes and schedules it from
// there.
//
// To add a job, define its args (a river.JobArgs) and a river.Worker for them,
// and register the worker with [AddWorker] where pear builds its [Queue].
// River's own tables are created by [Migrate], which pear's migrations run.
//
// Every queue reports to OpenTelemetry through River's otelriver middleware:
// a span for each insert and each job worked, linked to the span that
// inserted it, and River's river.* metrics, on the global providers pear's
// telemetry package sets up unless [WithTracerProvider] or
// [WithMeterProvider] says otherwise.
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

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"
	"github.com/riverqueue/rivercontrib/otelriver"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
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
	client  *river.Client[*sql.Tx]
	workers *river.Workers
	// workerCount is how many workers are registered: River can't start a
	// client with none, so Run then has nothing to do.
	workerCount int
}

type config struct {
	pollInterval   time.Duration
	listenPool     *pgxpool.Pool
	logger         *slog.Logger
	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider
	periodicJobs   []*river.PeriodicJob
}

// Option configures a [Queue].
type Option func(*config)

// AddWorker registers w to work jobs of its args' kind on q. A job can only
// be inserted once its worker is registered, and workers must be registered
// before [Queue.Run]. Registering after [New] lets a worker depend on what
// itself depends on q, such as a store that inserts its jobs.
func AddWorker[T river.JobArgs](q *Queue, w river.Worker[T]) {
	river.AddWorker(q.workers, w)
	q.workerCount++
}

// WithPollInterval sets how often the queue looks for new jobs. It bounds
// how long a job inserted in a transaction waits to start where nothing
// announces it: on SQLite, and on Postgres without [WithListenPool].
func WithPollInterval(d time.Duration) Option {
	return func(c *config) { c.pollInterval = d }
}

// WithListenPool gives the queue, on Postgres, connections to LISTEN on, as
// db.ListenPool returns, so a job starts as soon as its insert commits, on
// whichever pear instance has a free worker, rather than at the next poll.
// River announces at most one insert per queue every 100ms (its fetch
// cooldown), so a job inserted just after another can still wait for the
// poll.
// A nil pool is ignored, as is any pool on SQLite.
func WithListenPool(pool *pgxpool.Pool) Option {
	return func(c *config) { c.listenPool = pool }
}

// WithLogger sets the logger River reports to. The default is slog.Default
// at the time [New] is called.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) { c.logger = l }
}

// WithTracerProvider sets where the queue's spans go. The default is
// OpenTelemetry's global tracer provider at the time [New] is called.
func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(c *config) { c.tracerProvider = tp }
}

// WithMeterProvider sets where the queue's metrics go. The default is
// OpenTelemetry's global meter provider at the time [New] is called.
func WithMeterProvider(mp metric.MeterProvider) Option {
	return func(c *config) { c.meterProvider = mp }
}

// WithPeriodicJob has the queue insert the job args returns every interval,
// starting one interval after the queue starts. Only the queue elected leader
// among those on the database inserts it, so pear instances sharing a
// database insert it once between them. Its worker must be registered with
// [AddWorker] before [Queue.Run].
func WithPeriodicJob(interval time.Duration, args func() river.JobArgs) Option {
	return func(c *config) {
		c.periodicJobs = append(c.periodicJobs, river.NewPeriodicJob(
			river.PeriodicInterval(interval),
			func() (river.JobArgs, *river.InsertOpts) { return args(), nil },
			&river.PeriodicJobOpts{RunOnStart: false},
		))
	}
}

// WithPeriodicJobOnStart is [WithPeriodicJob] for work that must run once
// every period even when no queue leads for a whole period, as when pear
// restarts or changes leader more often than that: the leader also inserts
// the job when it starts leading. Its jobs are unique per period (River's
// UniqueOpts.ByPeriod, periods aligned to the Unix epoch), so restarts within
// one period insert it once. It runs at least once in every period in which a
// queue leads.
func WithPeriodicJobOnStart(period time.Duration, args func() river.JobArgs) Option {
	return func(c *config) {
		c.periodicJobs = append(c.periodicJobs, river.NewPeriodicJob(
			river.PeriodicInterval(period),
			func() (river.JobArgs, *river.InsertOpts) {
				return args(), &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{ByPeriod: period},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: true},
		))
	}
}

// New returns a Queue on gdb's database. Nothing is worked until [Queue.Run].
func New(gdb *gorm.DB, opts ...Option) (*Queue, error) {
	cfg := config{logger: slog.Default()}
	for _, opt := range opts {
		opt(&cfg)
	}
	driver, err := newDriver(gdb, cfg.listenPool)
	if err != nil {
		return nil, err
	}
	workers := river.NewWorkers()
	client, err := river.NewClient(driver, &river.Config{
		Logger:            cfg.logger,
		FetchPollInterval: cfg.pollInterval,
		Workers:           workers,
		PeriodicJobs:      cfg.periodicJobs,
		Middleware: []rivertype.Middleware{
			otelriver.NewMiddleware(&otelriver.MiddlewareConfig{
				// Links each job's work span to the span that inserted it,
				// such as the request whose write queued it.
				EnableTracePropagation:      true,
				EnableWorkSpanJobKindSuffix: true,
				TracerProvider:              cfg.tracerProvider,
				MeterProvider:               cfg.meterProvider,
			}),
		},
		Queues: map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: defaultMaxWorkers},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create river client: %w", err)
	}
	return &Queue{client: client, workers: workers}, nil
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
	if q.workerCount == 0 {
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
	driver, err := newDriver(gdb, nil)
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

// newDriver returns the River driver for gdb's dialect, on gdb's pool. On
// Postgres it listens for inserted jobs on listen, when that isn't nil.
func newDriver(gdb *gorm.DB, listen *pgxpool.Pool) (riverdriver.Driver[*sql.Tx], error) {
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, fmt.Errorf("jobs: database handle: %w", err)
	}
	switch db.DialectOf(gdb) {
	case db.Postgres:
		if listen != nil {
			return riverdatabasesql.NewWithPgxListener(sqlDB, listen), nil
		}
		return riverdatabasesql.New(sqlDB), nil
	case db.Sqlite:
		return riversqlite.New(sqlDB), nil
	default:
		return nil, fmt.Errorf("jobs: unsupported dialect %q", gdb.Name())
	}
}
