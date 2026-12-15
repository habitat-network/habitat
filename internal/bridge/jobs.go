package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/internal/jobs"
)

// Queues the bridge's jobs run on, and how many of each run at once.
const (
	QueueAccess   = "bridge_access"
	QueueContent  = "bridge_content"
	QueueBackfill = "bridge_backfill"

	accessWorkers   = 10
	contentWorkers  = 10
	backfillWorkers = 4
)

const (
	scheduleEvery = time.Minute
	watchdogEvery = 5 * time.Minute

	// accessDeadline and contentDeadline bound one run of a pass. A job's
	// River timeout is its deadline plus timeoutGrace, so a connector that
	// honours [Kit.Deadline] returns before River cancels it. River's
	// rescuer leaves a running job alone until its timeout has passed, so
	// a content job running past River's rescue delay of an hour is not
	// worked twice.
	accessDeadline  = 30 * time.Minute
	contentDeadline = 2 * time.Hour
	hostDeadline    = 5 * time.Minute
	timeoutGrace    = 5 * time.Minute

	// sliceLength is how long one slice of a content pass (a full crawl, an
	// incremental crawl, a prune) runs before the job goes to the back of its
	// queue.
	sliceLength = 10 * time.Minute
	// accessCheckEvery is how often, at most, a content pass asks whether
	// access work of its connection waits for its lock ([Kit.SliceDone]).
	accessCheckEvery = 30 * time.Second
	// lockFor is how far ahead the per-connection lock runs out; a running
	// job pushes it out again every lockExtendEvery.
	lockFor         = 5 * time.Minute
	lockExtendEvery = time.Minute
	// busySnooze is how long a job waits for its connection's lock, or for
	// an access job of its connection to run first.
	busySnooze = 30 * time.Second
	// waitingWithin is how soon a job snoozed or retried must be due to count
	// as waiting: a job that found the lock busy is scheduled busySnooze
	// ahead, and the margin covers clocks that differ between processes.
	waitingWithin = busySnooze + 10*time.Second
	// staleRunning is how long after its attempt began a running access job
	// stops counting as waiting: past it, River has timed it out, so the row
	// was left by a process that crashed. It is the timeout of every kind in
	// accessKinds; a kind added there with a longer one needs this raised.
	staleRunning = accessDeadline + timeoutGrace
	// waitingRows is how many rows jobWaiting reads, so stale running rows
	// do not hide one that waits.
	waitingRows = 20
	// fullRetryAfter is how long the schedule waits after a full crawl that
	// ran to the end but was partial before it inserts another.
	fullRetryAfter = time.Hour
	maxAttempts    = 5

	fullAttemptKey = kitStatePrefix + "full/attempted"
	fullTallyKey   = kitStatePrefix + "full/tally"
	pruneTallyKey  = kitStatePrefix + "prune/tally"
	// yieldedPrefix + a job kind marks when a content pass of that kind last
	// waited at the gate for access work (see [Host.passGate]).
	yieldedPrefix = kitStatePrefix + "yielded/"
	// yieldMemory is how long that mark lets the pass past the gate.
	yieldMemory = 10 * busySnooze
)

// accessKinds are the job kinds of a connection's access work: while one
// waits for the connection's lock, a content pass ends its slice early
// ([Kit.SliceDone]) and does not start a new one. Every kind that closes or
// opens access (push events, targeted access syncs) belongs here.
var accessKinds = []string{ //nolint:gochecknoglobals // a constant list
	AccessArgs{}.Kind(),
	IdentityArgs{}.Kind(),
}

// uniqueStates are the states in which a job blocks inserting another with
// its key. completed is left out, unlike River's default: a pass that
// finished must not block the next until River's cleaner runs a day later.
var uniqueStates = []rivertype.JobState{ //nolint:gochecknoglobals // a constant River takes as a slice
	rivertype.JobStateAvailable,
	rivertype.JobStatePending,
	rivertype.JobStateRunning,
	rivertype.JobStateRetryable,
	rivertype.JobStateScheduled,
}

// QueueOptions are what the bridge needs of pear's [jobs.Queue]: its three
// queues and the schedule tick.
func QueueOptions() []jobs.Option {
	return []jobs.Option{
		jobs.WithQueue(QueueAccess, accessWorkers),
		jobs.WithQueue(QueueContent, contentWorkers),
		jobs.WithQueue(QueueBackfill, backfillWorkers),
		jobs.WithPeriodic(scheduleEvery, func() river.JobArgs { return ScheduleArgs{} }, nil),
	}
}

// JobArgs are the args of a bridge job. [Host.RunNow] runs one.
type JobArgs interface {
	river.JobArgs
	river.JobArgsWithInsertOpts
	work(ctx context.Context, h *Host) error
	timeout() time.Duration
}

// RegisterWorkers registers a worker for every bridge job kind on the host's
// queue. Call it before the queue runs, and before anything inserts a bridge
// job: River refuses a job of a kind with no worker.
func (h *Host) RegisterWorkers() {
	RegisterWorkers(h.queue, func() *Host { return h })
}

// RegisterWorkers registers a worker for every bridge job kind on q, each
// working its jobs with the host host returns when a job runs. It is for a
// queue whose jobs are inserted before the host exists, as an [Observer]'s
// are: a worker that runs while host returns nil fails its job, and River
// retries it. Register the workers of a queue once.
func RegisterWorkers(q *jobs.Queue, host func() *Host) {
	jobs.AddWorker(q, &worker[ScheduleArgs]{host: host})
	jobs.AddWorker(q, &worker[AccessArgs]{host: host})
	jobs.AddWorker(q, &worker[IdentityArgs]{host: host})
	jobs.AddWorker(q, &worker[CrawlArgs]{host: host})
	jobs.AddWorker(q, &worker[FullArgs]{host: host})
	jobs.AddWorker(q, &worker[PruneArgs]{host: host})
	jobs.AddWorker(q, &worker[WatchdogArgs]{host: host})
	jobs.AddWorker(q, &worker[TeardownArgs]{host: host})
	jobs.AddWorker(q, &worker[LinkChangedArgs]{host: host})
	jobs.AddWorker(q, &worker[MemberChangedArgs]{host: host})
}

// RunNow runs one job's work here and now, as its worker would, and returns
// what the worker would return to River: nil, a river.JobSnooze or
// river.JobCancel error, or an error River would retry. Tests drive syncs
// through it.
func (h *Host) RunNow(ctx context.Context, args JobArgs) error {
	ctx, cancel := context.WithTimeout(ctx, args.timeout())
	defer cancel()
	return args.work(ctx, h)
}

type worker[T JobArgs] struct {
	river.WorkerDefaults[T]
	host func() *Host
}

// errNoHost fails a job worked before its queue's host exists.
var errNoHost = errors.New("bridge: no host works this queue yet")

func (w *worker[T]) Work(ctx context.Context, job *river.Job[T]) error {
	h := w.host()
	if h == nil {
		return errNoHost
	}
	return job.Args.work(ctx, h)
}

func (w *worker[T]) Timeout(job *river.Job[T]) time.Duration { return job.Args.timeout() }

// connectionJob are the insert options of a job unique by the args it tags
// river:"unique": per connection, for every job of a connection.
func connectionJob(queue string) river.InsertOpts {
	return river.InsertOpts{
		Queue:       queue,
		MaxAttempts: maxAttempts,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByState: uniqueStates},
	}
}

// ScheduleArgs is the tick that inserts every pass that is due.
type ScheduleArgs struct{}

func (ScheduleArgs) Kind() string { return "bridge_schedule" }

func (ScheduleArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueAccess,
		MaxAttempts: maxAttempts,
		UniqueOpts:  river.UniqueOpts{ByState: uniqueStates},
	}
}

func (ScheduleArgs) timeout() time.Duration { return hostDeadline }

// AccessArgs syncs a connection's permissions.
type AccessArgs struct {
	Connection ConnectionID `json:"connection" river:"unique"`
}

func (AccessArgs) Kind() string                 { return "bridge_access" }
func (AccessArgs) InsertOpts() river.InsertOpts { return connectionJob(QueueAccess) }
func (AccessArgs) timeout() time.Duration       { return accessDeadline + timeoutGrace }

// IdentityArgs tells a connection that a principal it watches changed.
type IdentityArgs struct {
	Connection ConnectionID `json:"connection" river:"unique"`
	Principal  Principal    `json:"principal"  river:"unique"`
}

func (IdentityArgs) Kind() string                 { return "bridge_identity" }
func (IdentityArgs) InsertOpts() river.InsertOpts { return connectionJob(QueueAccess) }
func (IdentityArgs) timeout() time.Duration       { return accessDeadline + timeoutGrace }

// CrawlArgs runs a connection's incremental crawl.
type CrawlArgs struct {
	Connection ConnectionID `json:"connection" river:"unique"`
}

func (CrawlArgs) Kind() string                 { return "bridge_crawl" }
func (CrawlArgs) InsertOpts() river.InsertOpts { return connectionJob(QueueContent) }
func (CrawlArgs) timeout() time.Duration       { return contentDeadline + timeoutGrace }

// FullArgs runs one slice of a connection's full crawl.
type FullArgs struct {
	Connection ConnectionID `json:"connection" river:"unique"`
}

func (FullArgs) Kind() string                 { return "bridge_full" }
func (FullArgs) InsertOpts() river.InsertOpts { return connectionJob(QueueBackfill) }
func (FullArgs) timeout() time.Duration       { return contentDeadline + timeoutGrace }

// PruneArgs runs a connection's prune.
type PruneArgs struct {
	Connection ConnectionID `json:"connection" river:"unique"`
}

func (PruneArgs) Kind() string                 { return "bridge_prune" }
func (PruneArgs) InsertOpts() river.InsertOpts { return connectionJob(QueueContent) }
func (PruneArgs) timeout() time.Duration       { return contentDeadline + timeoutGrace }

// WatchdogArgs suspends stale connections and revokes the grants of people
// who left their group.
type WatchdogArgs struct{}

func (WatchdogArgs) Kind() string { return "bridge_watchdog" }

// InsertOpts implements river.JobArgsWithInsertOpts: the schedule inserts
// it every tick, and it is unique per five minutes.
func (WatchdogArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueAccess,
		MaxAttempts: maxAttempts,
		UniqueOpts:  river.UniqueOpts{ByPeriod: watchdogEvery},
	}
}

func (WatchdogArgs) timeout() time.Duration { return hostDeadline }

// TeardownArgs deletes everything a removed connection made.
type TeardownArgs struct {
	Connection ConnectionID `json:"connection" river:"unique"`
}

func (TeardownArgs) Kind() string                 { return "bridge_teardown" }
func (TeardownArgs) InsertOpts() river.InsertOpts { return connectionJob(QueueContent) }
func (TeardownArgs) timeout() time.Duration       { return contentDeadline + timeoutGrace }

// pass is one kind of per-connection job.
type pass struct {
	// kind is the job's kind; set for the passes that wait at the gate.
	kind     string
	deadline time.Duration
	// supports reports whether the connector has the pass; a job of a
	// connector without it completes as a no-op.
	supports func(Connector) bool
	// waitFor are job kinds that, while waiting or running for the same
	// connection ([Host.jobWaiting]), make this job wait: access first, and
	// a full crawl yields to an incremental one between slices. It waits
	// once in a row, not more ([Host.passGate]).
	waitFor []string
	// sliced marks a content pass: its kit has a slice deadline, and its
	// SliceDone turns true early when access work waits ([Kit.SliceDone]).
	sliced bool
	// teardown passes run on a removed connection, with no connector.
	teardown bool
	// access marks the kit of an access sync (see [Kit.Partial]).
	access bool
	run    func(ctx context.Context, r *run) error
}

// run is one job's run of a pass.
type run struct {
	h         *Host
	conn      Connection
	connector Connector
	kit       *Kit
}

// runnable reports whether a connection's jobs run: it is enabled, and not
// suspended other than for staleness, which its access sync lifts.
func runnable(conn Connection) bool {
	return conn.Enabled && (!conn.Suspended || conn.SuspendReason == SuspendReasonStale)
}

// runPass runs p for connection id: it takes the connection's lock, builds
// the kit, runs the pass and maps what it returns to what River should do.
func (h *Host) runPass(ctx context.Context, id ConnectionID, p pass) error {
	conn, err := h.deps.Store.GetConnection(ctx, id)
	if errors.Is(err, ErrConnectionNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	var connector Connector
	var spaceTypes []syntax.NSID
	if p.teardown {
		if !removed(conn) {
			return nil
		}
	} else {
		if !runnable(conn) {
			return nil
		}
		connector, err = h.registry.connector(conn)
		if err != nil {
			return river.JobCancel(err)
		}
		if !p.supports(connector) {
			return nil
		}
		spaceTypes = connector.SpaceTypes()
	}
	ok, marked, err := h.passGate(ctx, id, p)
	if err != nil {
		return err
	}
	if !ok {
		return river.JobSnooze(busySnooze)
	}
	fence, err := h.lock(ctx, id, !p.teardown)
	if errors.Is(err, errLockBusy) {
		return river.JobSnooze(busySnooze)
	} else if err != nil {
		return err
	}
	defer fence.release(ctx)
	if marked {
		h.clearYielded(ctx, id, p.kind)
	}

	// The kit's deadline is wall-clock time, whatever the host's clock.
	runCtx, cancel := context.WithTimeout(ctx, p.deadline)
	defer cancel()
	k := h.newKit(conn, connector, spaceTypes, fence, time.Now().Add(p.deadline))
	k.access = p.access
	if p.access {
		k.run.setCoverageRun(coveragePassAccess, newRunID())
	}
	if p.sliced {
		k = k.WithSliceDeadline(time.Now().Add(h.sliceLength))
		k.preemptWhen(runCtx, func(ctx context.Context) (bool, error) {
			return h.jobWaiting(ctx, accessKinds, id)
		}, h.accessCheckEvery)
	}
	err = p.run(runCtx, &run{h: h, conn: conn, connector: connector, kit: k})
	return h.outcome(ctx, fence, err)
}

// passGate reports whether a job of p may go on to take the connection's
// lock: no job of p.waitFor waits, or the job already waited for one at the
// gate, within yieldMemory (marked: it goes past on that mark). Otherwise it
// marks that it waits, and the job snoozes busySnooze while the waiting
// work takes the lock.
//
// So the gate stops a content pass at most once in a row. Without the bound,
// access work always due (identity jobs, one per principal, or push events
// at the source's pace) would keep content from ever starting a slice. Access
// still goes first: the content run that gets past the gate yields at its
// first saved unit, since [Kit.SliceDone] sees the work waiting, and the next
// run waits at the gate again. The mark is in bridge_state, so it holds
// whichever process runs the job next, and it is cleared once the job holds
// the lock: a job that then found the lock busy keeps its pass.
func (h *Host) passGate(ctx context.Context, id ConnectionID, p pass) (ok, marked bool, err error) {
	if len(p.waitFor) == 0 {
		return true, false, nil
	}
	waiting, err := h.jobWaiting(ctx, p.waitFor, id)
	if err != nil || !waiting {
		return err == nil, false, err
	}
	key := yieldedPrefix + p.kind
	var rows []State
	err = h.deps.DB.WithContext(ctx).
		Where("connection = ? AND key = ?", id, key).Limit(1).Find(&rows).Error
	if err != nil {
		return false, false, fmt.Errorf("read %s: %w", key, err)
	}
	now := h.now().UTC()
	if len(rows) > 0 {
		var at time.Time
		if json.Unmarshal(rows[0].Value, &at) == nil && now.Sub(at) < yieldMemory {
			return true, true, nil
		}
	}
	raw, err := json.Marshal(now)
	if err != nil {
		return false, false, err
	}
	// Unfenced, like a limiter's pause: the job holds no lock yet.
	return false, false, putState(h.deps.DB.WithContext(ctx), id, key, raw)
}

// clearYielded drops the gate's mark for a job of kind that holds the lock:
// the next run of the pass waits at the gate again. A mark left behind
// expires with yieldMemory.
func (h *Host) clearYielded(ctx context.Context, id ConnectionID, kind string) {
	err := h.deps.DB.WithContext(ctx).
		Where("connection = ? AND key = ?", id, yieldedPrefix+kind).Delete(&State{}).Error
	if err != nil {
		slog.WarnContext(ctx, "bridge: clearing the gate's mark", "connection", id, "err", err)
	}
}

// outcome maps a pass's error to what River should do with its job.
func (h *Host) outcome(ctx context.Context, fence *jobFence, err error) error {
	var snooze *SnoozeError
	var creds *CredentialsError
	var config *ConfigError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrFenced):
		// The run lost its connection: removed, or its lock taken over. A
		// retry would be fenced too; the schedule inserts what is still due.
		// Checked first: whatever else the run met, it no longer speaks for
		// the connection.
		return river.JobCancel(err)
	case errors.As(err, &snooze):
		return river.JobSnooze(max(0, time.Until(snooze.Until)))
	case errors.As(err, &creds):
		return h.suspendAndCancel(ctx, fence, SuspendReasonCredentials, "", err)
	case errors.As(err, &config):
		return h.suspendAndCancel(ctx, fence, config.Reason, config.Remedy, err)
	default:
		return err
	}
}

// suspendAndCancel suspends the connection for cause and cancels the job,
// if the job still holds the connection's lock. A job that lost it was
// fenced: its credentials may have been rotated by the job that took over,
// so its error says nothing about the connection, and it is cancelled
// without suspending.
func (h *Host) suspendAndCancel(
	ctx context.Context, fence *jobFence, reason, remedy string, cause error,
) error {
	ctx = context.WithoutCancel(ctx)
	err := h.deps.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := fence.Check(ctx, tx); err != nil {
			return err
		}
		return h.setSuspended(ctx, tx, fence.id, true, reason, remedy)
	})
	switch {
	case errors.Is(err, ErrFenced):
		return river.JobCancel(fmt.Errorf("%w after: %w", ErrFenced, cause))
	case errors.Is(err, ErrConnectionRemoved), errors.Is(err, ErrConnectionNotFound):
		return river.JobCancel(cause)
	case err != nil:
		return fmt.Errorf("suspend after %w: %w", cause, err)
	}
	h.deps.readersChanged(ctx, fence.id)
	return river.JobCancel(cause)
}

// jobWaiting reports whether a job of one of kinds for connection id waits to
// run in River (see [firstWaiting]). It reads the earliest due rows, on
// SQLite and Postgres alike; on Postgres it filters by containment, which
// River's GIN index on args serves.
func (h *Host) jobWaiting(ctx context.Context, kinds []string, id ConnectionID) (bool, error) {
	params := river.NewJobListParams().
		Kinds(kinds...).
		States(rivertype.JobStateAvailable, rivertype.JobStateRunning,
			rivertype.JobStateScheduled, rivertype.JobStateRetryable).
		OrderBy(river.JobListOrderByScheduledAt, river.SortOrderAsc).
		First(waitingRows)
	if h.deps.DB.Name() == "postgres" {
		filter, err := json.Marshal(map[string]string{"connection": string(id)})
		if err != nil {
			return false, err
		}
		params = params.Where("args @> @filter::jsonb", river.NamedArgs{"filter": string(filter)})
	} else {
		params = params.Where("args ->> 'connection' = @connection",
			river.NamedArgs{"connection": string(id)})
	}
	res, err := h.queue.Client().JobList(ctx, params)
	if err != nil {
		return false, fmt.Errorf("list %v jobs: %w", kinds, err)
	}
	return firstWaiting(res.Jobs, time.Now()), nil
}

// firstWaiting reports whether one of jobs, in order of when they are due,
// waits at now: it is available; or running, and attempted within
// staleRunning (a row a crashed process left running is not waiting); or
// scheduled or retryable and due within waitingWithin. A job that found the
// connection's lock busy is scheduled busySnooze ahead, so a test of "due
// now" would almost never see it. Rows after the first scheduled one are due
// later still.
func firstWaiting(jobs []*rivertype.JobRow, now time.Time) bool {
	for _, job := range jobs {
		switch job.State {
		case rivertype.JobStateAvailable:
			return true
		case rivertype.JobStateRunning:
			if job.AttemptedAt == nil || now.Sub(*job.AttemptedAt) < staleRunning {
				return true
			}
		default:
			return job.ScheduledAt.Before(now.Add(waitingWithin))
		}
	}
	return false
}

// stamp updates the connection's row in a fenced transaction.
func (r *run) stamp(ctx context.Context, updates map[string]any) error {
	return r.kit.write(ctx, func(tx *gorm.DB) error {
		return tx.Model(&Connection{}).Where("id = ?", r.conn.ID).Updates(updates).Error
	})
}

func (a AccessArgs) work(ctx context.Context, h *Host) error {
	return h.runPass(ctx, a.Connection, pass{
		deadline: accessDeadline,
		supports: func(c Connector) bool { _, ok := c.(AccessSyncer); return ok },
		access:   true,
		run: func(ctx context.Context, r *run) error {
			syncer, _ := r.connector.(AccessSyncer)
			if err := syncer.SyncAccess(ctx, r.kit); err != nil {
				return err
			}
			now := h.now().UTC()
			// A partial sync ran, so the schedule waits for the next one, but
			// it is not a fresh view of who may read: it neither resets the
			// staleness clock nor lifts a suspension for staleness.
			partial := r.kit.Partial()
			var lifted, superseded bool
			err := r.kit.write(ctx, func(tx *gorm.DB) error {
				// The fence holds a share lock on the row (SQLite: the one
				// writer) until commit: what this reads stays true until then.
				var row Connection
				err := tx.Select("suspended", "suspend_reason", "suspend_epoch").
					Where("id = ?", r.conn.ID).Take(&row).Error
				if err != nil {
					return err
				}
				// Suspended since this run began (r.conn was read before the
				// connector was called), for any reason: what it read of who
				// may read is from before, so it stamps nothing. Not even
				// last_access_at: the schedule must not wait on it.
				if row.SuspendEpoch != r.conn.SuspendEpoch {
					superseded = row.Suspended && row.SuspendReason == SuspendReasonStale
					return nil
				}
				if partial {
					return tx.Model(&Connection{}).Where("id = ?", r.conn.ID).
						Update("last_access_at", now).Error
				}
				// Whole: what this sync did not report is reachable now.
				pass, runID := r.kit.run.coverageRun()
				if err := clearCoverage(tx, r.conn.ID, pass, runID); err != nil {
					return err
				}
				err = tx.Model(&Connection{}).Where("id = ?", r.conn.ID).
					Updates(map[string]any{"access_synced_at": now, "last_access_at": now}).Error
				if err != nil {
					return err
				}
				// A fresh access sync lifts a suspension for staleness, and
				// only that one.
				res := tx.Model(&Connection{}).
					Where("id = ? AND suspended AND suspend_reason = ?",
						r.conn.ID, SuspendReasonStale).
					Updates(map[string]any{
						"suspended": false, "suspend_reason": "", "suspend_remedy": "",
					})
				lifted = res.RowsAffected > 0
				return res.Error
			})
			switch {
			case err != nil:
				return err
			case superseded:
				// Marked stale since it began: the access sync Resume
				// inserted for the mark was skipped as a duplicate of this
				// one, so River runs this job again, from the start, instead.
				return river.JobSnooze(0)
			case lifted:
				h.deps.readersChanged(ctx, r.conn.ID)
			}
			return nil
		},
	})
}

func (a IdentityArgs) work(ctx context.Context, h *Host) error {
	return h.runPass(ctx, a.Connection, pass{
		deadline: accessDeadline,
		supports: func(c Connector) bool { _, ok := c.(IdentityWatcher); return ok },
		run: func(ctx context.Context, r *run) error {
			watcher, _ := r.connector.(IdentityWatcher)
			// Watches are keyed by the normalized principal; the observer and
			// the membership jobs insert it normalized already.
			p, err := NormalizePrincipal(a.Principal)
			if err != nil {
				return nil //nolint:nilerr // no watch can name it
			}
			var tags []string
			err = h.deps.DB.WithContext(ctx).Model(&Watch{}).
				Where("connection = ? AND principal = ?", r.conn.ID, p.String()).
				Order("tag").Pluck("tag", &tags).Error
			if err != nil {
				return fmt.Errorf("list watch tags: %w", err)
			}
			if len(tags) == 0 {
				return nil // unwatched since the job was inserted
			}
			before, err := r.identityView(ctx, p)
			if err != nil {
				return err
			}
			err = watcher.IdentityChanged(ctx, r.kit, IdentityChange{
				Principal: p,
				Tags:      tags,
				Member:    before.member,
				Resolved:  before.resolved,
			})
			if err != nil {
				return err
			}
			// A change that committed while this job ran found it running,
			// and River's unique key skipped its job as a duplicate: run
			// again for it.
			after, err := r.identityView(ctx, p)
			if err != nil {
				return err
			}
			if after != before {
				return river.JobSnooze(0)
			}
			return nil
		},
	})
}

// work runs one slice of the incremental crawl. The connector returned nil
// after [Kit.SliceDone] told it the slice was over (the kit records that it
// reported true): the slice ended, and the job snoozes for zero seconds to
// run the next, which resumes from the cursor the connector saved. It
// returned nil and was never told: the crawl finished, and last_crawl_at is
// stamped.
func (a CrawlArgs) work(ctx context.Context, h *Host) error {
	return h.runPass(ctx, a.Connection, pass{
		kind:     a.Kind(),
		deadline: contentDeadline,
		supports: func(c Connector) bool { _, ok := c.(IncrementalCrawler); return ok },
		waitFor:  accessKinds,
		sliced:   true,
		run: func(ctx context.Context, r *run) error {
			crawler, _ := r.connector.(IncrementalCrawler)
			err := crawler.CrawlChanges(ctx, r.kit)
			expired := errors.Is(err, ErrCursorExpired)
			if err != nil && !expired {
				return err
			}
			if !expired && r.kit.sliceEnded() {
				// The slice ended: the next resumes from the cursor the
				// connector saved. Only the crawl's real end is stamped.
				return river.JobSnooze(0)
			}
			// A crawl whose cursor expired hands over to a full crawl; it is
			// stamped too, so the schedule does not run it again every tick.
			now := h.now().UTC()
			return r.kit.write(ctx, func(tx *gorm.DB) error {
				err := tx.Model(&Connection{}).Where("id = ?", r.conn.ID).
					Update("last_crawl_at", now).Error
				if err != nil || !expired {
					return err
				}
				_, err = h.queue.InsertTx(ctx, tx, FullArgs{Connection: r.conn.ID}, nil)
				return err
			})
		},
	})
}

// work runs one slice of the full crawl, inside the connection's open item
// generation. How the worker tells the ends of a run apart:
//
//   - The connector returned nil after [Kit.SliceDone] told it the slice was
//     over (the kit records that SliceDone reported true): the slice ended.
//     The generation stays open and the job snoozes for zero seconds, which
//     puts it at the back of bridge_backfill without spending an attempt.
//     It is not re-inserted: River's unique key would refuse a new
//     bridge_full while this one is still running.
//   - It returned nil and was never told: the attempt finished. If it is not
//     partial, every item the generation did not touch is deleted and
//     LastFullAt and FullMappingVersion are stamped. A partial attempt sweeps
//     nothing. Either way the generation ends and the [FullCrawlPass]
//     checkpoints are cleared, so the next attempt lists the source from the
//     start in a new generation.
//
// SliceDone also turns true early when access work of the connection waits
// ([Kit.SliceDone]); such a slice ends like one whose time is up.
//
// The invariant: a generation that sweeps was covered end to end by one
// attempt that was not partial. Resuming happens only between the slices of
// one attempt; a partial attempt is never resumed, since an item it skipped
// would be swept by an attempt that started past it.
//
// An attempt is partial when its last slice ran past its deadline, when the
// connector called [Kit.MarkPartial] in any slice, or when failures make it
// so counted over every slice: each slice that stops, by ending, by an
// error, a snooze or a panic, adds its failures and mark to a tally kept in
// bridge_state, since a kit counts only its own run. A slice that ends adds
// all its touches; one that stops adds only those up to its last saved
// checkpoint, since its retry resumes there and touches the rest again.
// The tally is read before the connector runs, so [Kit.Partial] answers for
// the whole attempt.
func (a FullArgs) work(ctx context.Context, h *Host) error {
	return h.runPass(ctx, a.Connection, pass{
		kind:     a.Kind(),
		deadline: contentDeadline,
		supports: func(c Connector) bool { _, ok := c.(FullCrawler); return ok },
		waitFor:  append(slices.Clone(accessKinds), CrawlArgs{}.Kind()),
		sliced:   true,
		run: func(ctx context.Context, r *run) (err error) {
			crawler, _ := r.connector.(FullCrawler)
			k := r.kit
			gen, _, err := k.Items().BeginGeneration(ctx)
			if err != nil {
				return err
			}
			// Every slice of the attempt reports under the generation's id, so
			// the entries of earlier slices are the attempt's own at its end.
			k.run.setCoverageRun(coveragePassFull, fullRunID(gen))
			carried, err := r.readTally(ctx, fullTallyKey, gen)
			if err != nil {
				return err
			}
			k.carry(FullCrawlPass, carried)
			// Until the slice has saved its tally or ended the attempt,
			// every way out of it saves the tally: an error, a snooze or a
			// panic would otherwise lose a MarkPartial, and a later clean
			// slice would sweep what this one skipped. A slice that stops
			// short keeps its mark and failures, and its touches up to its
			// last checkpoint ([Kit.stoppedTally]): its retry resumes there
			// and touches the later items again, which counted once per try
			// would dilute the attempt's failures until a partial attempt
			// passed as whole.
			tallied := false
			defer func() {
				if !tallied {
					err = r.keepStoppedTally(ctx, fullTallyKey, err)
				}
			}()
			if err := crawler.CrawlAll(ctx, k); err != nil {
				return err
			}
			if k.sliceEnded() {
				if err := r.saveTally(ctx, fullTallyKey, k.tally()); err != nil {
					return err
				}
				tallied = true
				return river.JobSnooze(0)
			}
			now := h.now().UTC()
			if k.Partial() {
				err := r.endFullAttempt(ctx, now, false)
				tallied = err == nil
				return err
			}
			if err := sweep(ctx, k, gen); err != nil {
				return err
			}
			if err := r.endFullAttempt(ctx, now, true); err != nil {
				return err
			}
			// The attempt's tally is gone with it; nothing to keep.
			tallied = true
			return r.stamp(ctx, map[string]any{
				"last_full_at":         now,
				"full_mapping_version": r.connector.MappingVersion(),
			})
		},
	})
}

// sweep deletes the records of every item generation gen did not touch.
func sweep(ctx context.Context, k *Kit, gen int64) error {
	last := ""
	for item, err := range k.Items().Stale(ctx, gen) {
		if err != nil {
			return err
		}
		// Stale yields an item once per collection; Delete takes them all.
		if item.ExternalID == last {
			continue
		}
		last = item.ExternalID
		if err := k.Records(item.Space).Delete(ctx, item.ExternalID); err != nil {
			return fmt.Errorf("sweep %s: %w", item.ExternalID, err)
		}
	}
	return nil
}

// endFullAttempt ends a full crawl's attempt that ran to its end, partial or
// not, in one fenced transaction: it stores when, so the schedule does not
// retry a partial one every tick; ends the item generation; and drops the
// attempt's tally and its [FullCrawlPass] checkpoints. The next attempt
// starts from the beginning, in a new generation, and counts afresh.
func (r *run) endFullAttempt(ctx context.Context, at time.Time, whole bool) error {
	raw, err := json.Marshal(at)
	if err != nil {
		return err
	}
	cp, err := checkpointKey(FullCrawlPass, "")
	if err != nil {
		return err
	}
	return r.kit.write(ctx, func(tx *gorm.DB) error {
		if err := putState(tx, r.conn.ID, fullAttemptKey, raw); err != nil {
			return err
		}
		if err := deleteCheckpoints(tx, r.conn.ID, cp); err != nil {
			return err
		}
		if whole {
			// What no slice of the attempt reported is reachable now.
			pass, runID := r.kit.run.coverageRun()
			if err := clearCoverage(tx, r.conn.ID, pass, runID); err != nil {
				return err
			}
		}
		return tx.Where("connection = ? AND key IN ?", r.conn.ID,
			[]string{fullTallyKey, genOpenKey}).Delete(&State{}).Error
	})
}

// sliceTally is what the ended slices of a sliced pass (a full crawl's
// attempt, a prune) touched and failed, and whether the connector marked any
// of them partial.
type sliceTally struct {
	// Generation is the item generation of a full crawl's attempt; zero for
	// a prune.
	Generation        int64
	Touches, Failures int
	Partial           bool `json:",omitempty"`
}

// readTally returns the tally kept under key of the pass in generation gen;
// a tally of another generation is a leftover, and counts nothing.
func (r *run) readTally(ctx context.Context, key string, gen int64) (sliceTally, error) {
	var rows []State
	err := r.h.deps.DB.WithContext(ctx).
		Where("connection = ? AND key = ?", r.conn.ID, key).Limit(1).Find(&rows).Error
	if err != nil {
		return sliceTally{}, fmt.Errorf("read tally %q: %w", key, err)
	}
	t := sliceTally{Generation: gen}
	if len(rows) == 0 {
		return t, nil
	}
	var stored sliceTally
	if err := json.Unmarshal(rows[0].Value, &stored); err != nil {
		return sliceTally{}, fmt.Errorf("decode tally %q: %w", key, err)
	}
	if stored.Generation != gen {
		return t, nil
	}
	return stored, nil
}

// isSnooze reports whether err asks River, or the host, to snooze the job.
func isSnooze(err error) bool {
	var riverSnooze *river.JobSnoozeError
	var snooze *SnoozeError
	return errors.As(err, &riverSnooze) || errors.As(err, &snooze)
}

// keepStoppedTally saves, under key, the tally of a slice that stopped short
// ([Kit.stoppedTally]) without saving its tally or ending its pass, and
// returns what the slice returns: err, or the save's failure with it. Until
// the slice has saved its tally or ended the pass, every way out of it saves
// the tally: an error, a snooze or a panic would otherwise lose a
// MarkPartial, and a later clean slice would end the pass as whole.
func (r *run) keepStoppedTally(ctx context.Context, key string, err error) error {
	saveErr := r.keepTally(ctx, key, r.kit.stoppedTally())
	switch {
	case saveErr == nil:
		return err
	case err == nil:
		return saveErr
	case isSnooze(err):
		// A tally that could not be saved replaces a snooze with an error,
		// so River retries rather than running the next slice at once.
		return fmt.Errorf("%w; the slice snoozed with: %v", saveErr, err)
	default:
		// Wrapped, so outcome still sees a credentials or config error and
		// suspends.
		return fmt.Errorf("%w; the slice stopped with: %w", saveErr, err)
	}
}

// keepTally saves t under key when a slice stops, however it stops: by then
// the run's context may be done, so it writes outside it, still fenced. A
// fenced write is not an error here: the connection's new holder keeps its
// own tally.
func (r *run) keepTally(ctx context.Context, key string, t sliceTally) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := r.saveTally(ctx, key, t); err != nil && !errors.Is(err, ErrFenced) {
		return fmt.Errorf("save tally %q: %w", key, err)
	}
	return nil
}

func (r *run) saveTally(ctx context.Context, key string, t sliceTally) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return r.kit.write(ctx, func(tx *gorm.DB) error {
		return putState(tx, r.conn.ID, key, raw)
	})
}

// work runs one slice of the prune. The ends of a run are told apart as for
// [CrawlArgs]: nil after [Kit.SliceDone] reported true ends the slice, and
// the job snoozes for zero seconds to run the next, which resumes from the
// connector's [PrunePass] checkpoints; nil otherwise ends the prune, which
// clears those checkpoints and stamps last_prune_at in one fenced write.
//
// A prune deletes only what it observed gone, so it is safe to resume. Like
// a full crawl's attempt, it keeps a tally across its slices in
// bridge_state, so [Kit.Partial] answers for the whole prune: each slice
// that stops adds its failures and mark, and its touches up to its last
// [PrunePass] checkpoint.
func (a PruneArgs) work(ctx context.Context, h *Host) error {
	return h.runPass(ctx, a.Connection, pass{
		kind:     a.Kind(),
		deadline: contentDeadline,
		supports: func(c Connector) bool { _, ok := c.(Pruner); return ok },
		waitFor:  accessKinds,
		sliced:   true,
		run: func(ctx context.Context, r *run) (err error) {
			pruner, _ := r.connector.(Pruner)
			k := r.kit
			// The tally and the PrunePass checkpoints belong to the
			// connection, not to this job: a prune job River discarded
			// (attempts spent) leaves them, and the next prune resumes
			// that one's place and keeps its mark and failures. That is
			// conservative: a prune deletes only what it observes gone, so
			// resuming skips nothing that must stay, and a carried mark
			// only makes the prune more partial; the next whole prune
			// clears both.
			carried, err := r.readTally(ctx, pruneTallyKey, 0)
			if err != nil {
				return err
			}
			k.carry(PrunePass, carried)
			tallied := false
			defer func() {
				if !tallied {
					err = r.keepStoppedTally(ctx, pruneTallyKey, err)
				}
			}()
			if err := pruner.Prune(ctx, k); err != nil {
				return err
			}
			if k.sliceEnded() {
				if err := r.saveTally(ctx, pruneTallyKey, k.tally()); err != nil {
					return err
				}
				tallied = true
				return river.JobSnooze(0)
			}
			err = r.endPrune(ctx, h.now().UTC())
			tallied = err == nil
			return err
		},
	})
}

// endPrune ends a prune that ran to its end: it drops the prune's tally and
// its [PrunePass] checkpoints, so the next prune starts from the beginning
// and counts afresh, and stamps last_prune_at, in one fenced transaction.
func (r *run) endPrune(ctx context.Context, at time.Time) error {
	cp, err := checkpointKey(PrunePass, "")
	if err != nil {
		return err
	}
	return r.kit.write(ctx, func(tx *gorm.DB) error {
		if err := deleteCheckpoints(tx, r.conn.ID, cp); err != nil {
			return err
		}
		err := tx.Where("connection = ? AND key = ?", r.conn.ID, pruneTallyKey).
			Delete(&State{}).Error
		if err != nil {
			return err
		}
		return tx.Model(&Connection{}).Where("id = ?", r.conn.ID).
			Update("last_prune_at", at).Error
	})
}

// work deletes every space and role the connection made, then every row it
// owns. Its fence passes while the connection is disabled for removal, and
// only once no other job of the connection holds the lock.
func (a TeardownArgs) work(ctx context.Context, h *Host) error {
	return h.runPass(ctx, a.Connection, pass{
		deadline: contentDeadline,
		teardown: true,
		run: func(ctx context.Context, r *run) error {
			k := r.kit
			spaces, err := k.Spaces().List(ctx)
			if err != nil {
				return err
			}
			// Spaces first: their policies name the connection's roles.
			for _, sp := range spaces {
				if err := k.Spaces().Delete(ctx, sp.Space); err != nil {
					return err
				}
			}
			var roles []string
			err = h.deps.DB.WithContext(ctx).Model(&Role{}).
				Where("connection = ?", r.conn.ID).Order("role_id").
				Pluck("role_id", &roles).Error
			if err != nil {
				return fmt.Errorf("list roles: %w", err)
			}
			for _, role := range roles {
				if err := k.Roles().Delete(ctx, role); err != nil {
					return err
				}
			}
			if err := h.deleteAccountLinks(ctx, r); err != nil {
				return err
			}
			return k.write(ctx, func(tx *gorm.DB) error {
				return h.deps.Store.WithTx(tx).DeleteConnectionRows(ctx, r.conn.ID)
			})
		},
	})
}

// deleteAccountLinks deletes the group's links of accounts at the torn-down
// connection's source, through the link store, so its index and observers
// follow. A group has one connection per source ([Host.CreateConnection]),
// so none of the source remains to use them once the connection is torn
// down, and a later one starts with none. Each link is deleted whoever it
// names now, so one re-pointed since the listing goes too.
//
// Each delete is fenced as the teardown's other writes are: its transaction
// first checks, holding the connection's row FOR SHARE, that the row still
// exists and this run still holds its lock. While that row exists the group
// can have no other connection to the source, and the row is deleted only by
// the run holding the lock, so a delete that passes the fence cannot delete
// a link of a later connection, and a stale run's is [ErrFenced].
func (h *Host) deleteAccountLinks(ctx context.Context, r *run) error {
	if h.deps.Links == nil {
		return nil
	}
	conn := r.conn
	var rows []LinkRow
	err := h.deps.DB.WithContext(ctx).
		Where(`"group" = ? AND kind = ? AND source = ?`, conn.Group, PrincipalAccount, conn.Source).
		Order("rkey").Find(&rows).Error
	if err != nil {
		return fmt.Errorf("list account links: %w", err)
	}
	if h.teardownListed != nil {
		h.teardownListed()
	}
	for _, row := range rows {
		if err := h.deps.Links.DeleteGuarded(
			ctx, conn.Group, row.Principal(), r.kit.fence.Check,
		); err != nil {
			return err
		}
	}
	return nil
}

// work inserts every pass that is due, for every connection whose jobs run,
// the teardown of every removed connection, and the watchdog.
func (ScheduleArgs) work(ctx context.Context, h *Host) error {
	conns, err := h.deps.Store.ListConnections(ctx)
	if err != nil {
		return err
	}
	now := h.now()
	var errs []error
	for _, conn := range conns {
		if removed(conn) {
			// Again, in case its teardown was cancelled or ran out of
			// attempts; a waiting one makes this a no-op.
			if _, err := h.queue.Insert(ctx, TeardownArgs{Connection: conn.ID}, nil); err != nil {
				errs = append(errs, fmt.Errorf("insert teardown for %s: %w", conn.ID, err))
			}
			continue
		}
		if !runnable(conn) {
			continue
		}
		connector, err := h.registry.connector(conn)
		if err != nil {
			slog.WarnContext(ctx, "bridge: scheduling connection", "connection", conn.ID,
				"err", err)
			continue
		}
		due, err := h.due(ctx, conn, connector, now)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, args := range due {
			if _, err := h.queue.Insert(ctx, args, nil); err != nil {
				errs = append(errs, fmt.Errorf("insert %s for %s: %w", args.Kind(), conn.ID, err))
			}
		}
	}
	if _, err := h.queue.Insert(ctx, WatchdogArgs{}, nil); err != nil {
		errs = append(errs, fmt.Errorf("insert watchdog: %w", err))
	}
	return errors.Join(errs...)
}

// due returns the jobs of conn that are due at now. River's unique keys drop
// those already waiting or running.
func (h *Host) due(
	ctx context.Context, conn Connection, connector Connector, now time.Time,
) ([]JobArgs, error) {
	var out []JobArgs
	if _, ok := connector.(AccessSyncer); ok &&
		isDue(conn.LastAccessAt, cmpOr(conn.AccessEvery, DefaultAccessEvery), now) {
		out = append(out, AccessArgs{Connection: conn.ID})
	}
	_, incremental := connector.(IncrementalCrawler)
	if incremental && isDue(conn.LastCrawlAt, cmpOr(conn.CrawlEvery, DefaultCrawlEvery), now) {
		out = append(out, CrawlArgs{Connection: conn.ID})
	}
	if _, ok := connector.(Pruner); ok &&
		isDue(conn.LastPruneAt, cmpOr(conn.PruneEvery, DefaultPruneEvery), now) {
		out = append(out, PruneArgs{Connection: conn.ID})
	}
	if _, ok := connector.(FullCrawler); ok {
		want := conn.LastFullAt == nil ||
			connector.MappingVersion() > conn.FullMappingVersion ||
			(!incremental && isDue(conn.LastFullAt, cmpOr(conn.FullEvery, DefaultFullEvery), now))
		if want {
			attempted, err := h.lastFullAttempt(ctx, conn.ID)
			if err != nil {
				return nil, err
			}
			if isDue(attempted, fullRetryAfter, now) {
				out = append(out, FullArgs{Connection: conn.ID})
			}
		}
	}
	return out, nil
}

func (h *Host) lastFullAttempt(ctx context.Context, id ConnectionID) (*time.Time, error) {
	var rows []State
	err := h.deps.DB.WithContext(ctx).
		Where("connection = ? AND key = ?", id, fullAttemptKey).Limit(1).Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("read full crawl attempt: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	var at time.Time
	if err := json.Unmarshal(rows[0].Value, &at); err != nil {
		return nil, fmt.Errorf("decode full crawl attempt: %w", err)
	}
	return &at, nil
}

// isDue reports whether a pass last run at last (nil: never) is due at now.
func isDue(last *time.Time, every time.Duration, now time.Time) bool {
	return last == nil || !now.Before(last.Add(every))
}

func cmpOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// work suspends connections whose access sync is stale, and revokes every
// grant connections of a group made to someone no longer in it, for every
// connection; then, for as many connections as reconcileBudget allows,
// starting after the one the last tick started with, removes relationship
// tuples no grant accounts for. The cheap checks come first so a slow
// reconciliation never leaves a connection unchecked.
func (WatchdogArgs) work(ctx context.Context, h *Host) error {
	conns, err := h.deps.Store.ListConnections(ctx)
	if err != nil {
		return err
	}
	now := h.now()
	var errs []error
	var groups []syntax.DID
	seen := map[syntax.DID]bool{}
	for _, conn := range conns {
		if !seen[conn.Group] {
			seen[conn.Group] = true
			groups = append(groups, conn.Group)
		}
		if err := h.suspendIfStale(ctx, conn, now); err != nil {
			errs = append(errs, err)
		}
	}
	for _, group := range groups {
		if err := h.revokeFormerMembers(ctx, group); err != nil {
			errs = append(errs, err)
		}
	}
	if err := h.reconcileAll(ctx, conns); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// reconcileAll runs [Host.reconcileTuples] for conns, in id order starting
// after the connection the last call started with, until reconcileBudget
// runs out. The connection running when it does is cut short; its cursor
// keeps what it finished.
func (h *Host) reconcileAll(ctx context.Context, conns []Connection) error {
	if len(conns) == 0 {
		return nil
	}
	conns = slices.Clone(conns)
	slices.SortFunc(
		conns,
		func(a, b Connection) int { return strings.Compare(string(a.ID), string(b.ID)) },
	)
	h.reconcileMu.Lock()
	start, _ := slices.BinarySearchFunc(
		conns,
		h.reconcileFrom,
		func(c Connection, id ConnectionID) int { return strings.Compare(string(c.ID), string(id)) },
	)
	if start < len(conns) && conns[start].ID == h.reconcileFrom {
		start++
	}
	start %= len(conns)
	h.reconcileFrom = conns[start].ID
	h.reconcileMu.Unlock()

	budgetCtx, cancel := context.WithTimeout(ctx, h.reconcileBudget)
	defer cancel()
	var errs []error
	for i := range conns {
		if budgetCtx.Err() != nil {
			break
		}
		conn := conns[(start+i)%len(conns)]
		err := h.reconcileTuples(budgetCtx, conn)
		if err != nil && ctx.Err() == nil && budgetCtx.Err() != nil {
			break // out of budget, not failed: a later tick carries on
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// suspendIfStale suspends conn, with reason stale, if its connector syncs
// access and its last sync (before the first, its enabling, or with neither
// its creation) is older than MaxAccessStaleness. It clears last_access_at,
// so the schedule's next tick inserts the access sync that lifts the mark.
func (h *Host) suspendIfStale(ctx context.Context, conn Connection, now time.Time) error {
	if !conn.Enabled || conn.Suspended {
		return nil
	}
	connector, err := h.registry.connector(conn)
	if err != nil {
		return nil // nothing syncs its access; the schedule logs the source
	}
	if _, ok := connector.(AccessSyncer); !ok {
		return nil
	}
	// Before its first access sync, staleness counts from when the
	// connection was enabled: one created long before is not stale yet. A
	// connection enabled before enabled_at existed counts from creation.
	// Once synced, it counts from the sync only: enabling again cannot push
	// back a stale sync.
	synced := conn.CreatedAt
	switch {
	case conn.AccessSyncedAt != nil:
		synced = *conn.AccessSyncedAt
	case conn.EnabledAt != nil:
		synced = *conn.EnabledAt
	}
	if now.Sub(synced) <= MaxAccessStaleness {
		return nil
	}
	// Conditional, so it never overrides a suspension or removal made since
	// the connection was read.
	res := h.deps.DB.WithContext(ctx).Model(&Connection{}).
		Where("id = ? AND enabled AND NOT suspended", conn.ID).
		Updates(map[string]any{
			"suspended": true, "suspend_reason": SuspendReasonStale, "suspend_remedy": "",
			"suspend_epoch": gorm.Expr("suspend_epoch + 1"), "last_access_at": nil,
		})
	if res.Error != nil {
		return fmt.Errorf("suspend stale connection %s: %w", conn.ID, res.Error)
	}
	if res.RowsAffected > 0 {
		h.deps.readersChanged(ctx, conn.ID)
	}
	return nil
}

// revokeFormerMembers revokes every grant connections of group made to
// someone who is no longer a member of it. Membership is read in batches.
func (h *Host) revokeFormerMembers(ctx context.Context, group syntax.DID) error {
	grantees, err := h.deps.Store.Grantees(ctx, group)
	if err != nil {
		return err
	}
	members, err := h.deps.Groups.MembershipsAmong(ctx, group, grantees)
	if err != nil {
		return fmt.Errorf("read memberships of %s: %w", group, err)
	}
	var errs []error
	for _, did := range grantees {
		if _, member := members[did]; member {
			continue
		}
		// Former only: they may have rejoined, and been granted again, since
		// their membership was read.
		if err := h.deps.Store.RevokeFormerMemberGrants(ctx, h.deps, group, did); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// errLockBusy is returned by lock when another job holds the connection.
var errLockBusy = errors.New("bridge connection is locked by another job")

// jobFence is a job's hold on its connection's lock, and the [Fence] of its
// kit: a write passes only while the connection's row still holds the lock
// value this job set (and, unless the job is a teardown, is enabled).
type jobFence struct {
	h              *Host
	id             ConnectionID
	requireEnabled bool

	mu sync.Mutex
	// held is the lock value the row has; extending is the value an
	// extension is writing, also accepted until it commits or fails.
	held, extending time.Time

	stop chan struct{}
	done chan struct{}
}

// lockValue returns the lock value of a lock taken or extended at now, in
// the precision both dialects store.
func (h *Host) lockValue(now time.Time) time.Time {
	return now.UTC().Add(h.lockFor).Truncate(time.Microsecond)
}

// lock takes connection id's lock with a conditional update, the one
// mechanism on both dialects, and keeps extending it until released.
func (h *Host) lock(ctx context.Context, id ConnectionID, requireEnabled bool) (*jobFence, error) {
	now := h.now().UTC()
	value := h.lockValue(now)
	res := h.deps.DB.WithContext(ctx).Model(&Connection{}).
		Where("id = ? AND (locked_until IS NULL OR locked_until < ?)", id, now).
		Update("locked_until", value)
	if res.Error != nil {
		return nil, fmt.Errorf("lock connection: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return nil, errLockBusy
	}
	f := &jobFence{
		h: h, id: id, requireEnabled: requireEnabled, held: value,
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	go f.keepExtending(context.WithoutCancel(ctx))
	return f, nil
}

func (f *jobFence) keepExtending(ctx context.Context) {
	defer close(f.done)
	ticker := time.NewTicker(f.h.extendEvery)
	defer ticker.Stop()
	for {
		select {
		case <-f.stop:
			return
		case <-ticker.C:
			if !f.extend(ctx) {
				return
			}
		}
	}
}

// extend pushes the lock out, and reports whether the job may still hold it:
// false only when the row no longer has the job's lock value. A failed update
// is logged and tried again at the next tick, before the lock runs out.
func (f *jobFence) extend(ctx context.Context) bool {
	next := f.h.lockValue(f.h.now())
	f.mu.Lock()
	held := f.held
	f.extending = next
	f.mu.Unlock()
	res := f.h.deps.DB.WithContext(ctx).Model(&Connection{}).
		Where("id = ? AND locked_until = ?", f.id, held).
		Update("locked_until", next)
	extended := res.Error == nil && res.RowsAffected == 1
	f.mu.Lock()
	if extended {
		f.held = next
	}
	f.extending = time.Time{}
	f.mu.Unlock()
	if res.Error != nil {
		slog.WarnContext(ctx, "bridge: extending connection lock", "connection", f.id,
			"err", res.Error)
		return true
	}
	return extended
}

// release stops extending the lock and clears it, if the job still holds it.
func (f *jobFence) release(ctx context.Context) {
	close(f.stop)
	<-f.done
	f.mu.Lock()
	held := f.held
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := f.h.deps.DB.WithContext(ctx).Model(&Connection{}).
		Where("id = ? AND locked_until = ?", f.id, held).
		Update("locked_until", nil).Error
	if err != nil {
		// The lock runs out by itself within lockFor.
		slog.WarnContext(ctx, "bridge: releasing connection lock", "connection", f.id,
			"err", err)
	}
}

// Check implements [Fence]. It reads only the connection's row, under a
// share lock on Postgres (SQLite serializes writers already): no other row is
// locked, so it cannot invert the lock order of the group lock a kit write
// takes after it. Holding the share lock to commit means the job's lock
// cannot be taken over, nor the connection removed, under a write that
// passed.
func (f *jobFence) Check(ctx context.Context, tx *gorm.DB) error {
	var row Connection
	err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "SHARE"}).
		Select("enabled", "locked_until").Where("id = ?", f.id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrFenced
	} else if err != nil {
		return fmt.Errorf("check fence: %w", err)
	}
	if (f.requireEnabled && !row.Enabled) || row.LockedUntil == nil {
		return ErrFenced
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if row.LockedUntil.Equal(f.held) ||
		(!f.extending.IsZero() && row.LockedUntil.Equal(f.extending)) {
		return nil
	}
	return ErrFenced
}
