package spaces

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/habitat-network/habitat/internal/spaceevents"
)

// EventSequencer numbers the event log's pending events. [Store] is the one
// in pear.
type EventSequencer interface {
	// SequenceEvents numbers the events committed before the call and
	// returns the log's head.
	SequenceEvents(ctx context.Context) (EventSeq, error)
}

// eventsChannel is the Postgres NOTIFY channel a sequencing run announces the
// log's new head on, for every pear instance's [EventLog.Run] to hear.
const eventsChannel = "space_events"

// listenRetryDelay is how long [EventLog.Run] waits before it reconnects
// after losing its LISTEN connection.
const listenRetryDelay = time.Second

// EventLog is what readers of the event log share in one process: a wake
// whenever events are numbered, and one sequencing run for everyone who asks
// at once. A store's is [Store.Events].
//
// Nobody polls. Events are numbered when something adds one: the log listens
// for the store's events ([EventLog.Listen]) and runs the sequencer after
// each is committed. Readers are woken when a run here numbers something,
// and, on Postgres, when a run on any pear instance does ([EventLog.Run]).
//
// A wake carries nothing: woken readers read the log themselves, so there is
// no per-reader queue to fill up.
type EventLog struct {
	source EventSequencer

	wakeMu sync.Mutex
	// wake is closed, and replaced, on the next Wake.
	wake chan struct{}

	// running is held for a whole sequencing run, so runs don't overlap.
	running sync.Mutex

	mu sync.Mutex
	// started counts runs begun, and finished is the count as of the latest
	// run that succeeded, whose head is kept for the callers it covers.
	started, finished uint64
	head              EventSeq
	// asking counts the Sequence calls in progress.
	asking int
}

// NewEventLog returns an EventLog numbering events with source, with no
// waiters.
func NewEventLog(source EventSequencer) *EventLog {
	return &EventLog{source: source, wake: make(chan struct{})}
}

// Wait returns a channel that is closed on the next [EventLog.Wake]. Take it
// before reading the log, so an event committed during the read still wakes
// the caller afterwards.
func (l *EventLog) Wait() <-chan struct{} {
	l.wakeMu.Lock()
	defer l.wakeMu.Unlock()
	return l.wake
}

// Listen registers the log for the changes that add events to it: after each
// is committed, the log numbers what is pending, which wakes its readers.
// The listener runs from the event's dispatch job, so a change made inside a
// caller's larger transaction is looked for only once that commits, and one
// committed as pear stops is numbered when its job is worked.
func (l *EventLog) Listen(events *spaceevents.Dispatcher) {
	events.RecordsWritten.Async(func(ctx context.Context, _ spaceevents.RecordsWritten) error {
		return l.sequence(ctx)
	})
	events.RemoteRecordsSynced.Async(
		func(ctx context.Context, _ spaceevents.RemoteRecordsSynced) error {
			return l.sequence(ctx)
		})
	events.SpaceDeleted.Async(func(ctx context.Context, _ spaceevents.SpaceDeleted) error {
		return l.sequence(ctx)
	})
}

func (l *EventLog) sequence(ctx context.Context) error {
	_, err := l.Sequence(ctx)
	return err
}

// Run wakes the log's readers when any pear instance numbers events, until
// ctx ends: it holds a LISTEN on the channel sequencing runs announce on,
// from listen, a pool as db.ListenPool returns. Readers are also woken each
// time the connection is made, in case something was announced while there
// was none. With a nil pool, as on SQLite, where there is one instance and
// its own runs wake its readers, Run only waits for ctx.
func (l *EventLog) Run(ctx context.Context, listen *pgxpool.Pool) error {
	if listen == nil {
		<-ctx.Done()
		return context.Cause(ctx)
	}
	for {
		err := l.listen(ctx, listen)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		slog.WarnContext(ctx, "event log: lost the listen connection, reconnecting", "err", err)
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(listenRetryDelay):
		}
	}
}

// listen wakes readers on each notification from one connection, until it
// fails or ctx ends.
func (l *EventLog) listen(ctx context.Context, pool *pgxpool.Pool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire listen connection: %w", err)
	}
	// A connection that failed is closed, not reused, when released.
	defer conn.Release()
	if _, err := conn.Exec(ctx, "LISTEN "+eventsChannel); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	for {
		l.Wake()
		if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
			return fmt.Errorf("wait for notification: %w", err)
		}
	}
}

// Wake wakes every reader waiting at the head of the log.
func (l *EventLog) Wake() {
	l.wakeMu.Lock()
	defer l.wakeMu.Unlock()
	close(l.wake)
	l.wake = make(chan struct{})
}

// Sequence numbers the events committed before the call and returns the
// log's head. Callers that ask together share one run, since each needs the
// same events numbered. A run that moves the head wakes the log's readers.
//
// A caller is served by a run that started after it asked, never by one
// already in flight, which may have looked for pending events before the
// caller's event committed.
func (l *EventLog) Sequence(ctx context.Context) (EventSeq, error) {
	l.mu.Lock()
	asked := l.started
	l.asking++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.asking--
		l.mu.Unlock()
	}()

	l.running.Lock()
	defer l.running.Unlock()
	l.mu.Lock()
	if l.finished > asked {
		// A run that began after this call asked has finished.
		head := l.head
		l.mu.Unlock()
		return head, nil
	}
	l.started++
	run := l.started
	l.mu.Unlock()

	head, err := l.source.SequenceEvents(ctx)
	if err != nil {
		// Not shared: it may be this caller's own cancellation.
		return 0, err
	}
	l.mu.Lock()
	moved := head != l.head
	l.finished, l.head = run, head
	l.mu.Unlock()
	if moved {
		// Readers here are woken without waiting for the announcement to
		// come back round, or where there is none: on SQLite, and where the
		// listen connection can't hear one.
		l.Wake()
	}
	return head, nil
}
