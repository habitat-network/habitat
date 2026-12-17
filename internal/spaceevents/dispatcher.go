// Package spaceevents is how the parts of pear hear that a space changed.
// The code that makes a change emits a typed event on a [Topic] of the
// [Dispatcher], inside the transaction of the change, and knows nothing of
// who listens.
//
// A listener is one of two kinds. A synchronous listener ([Topic.Sync]) runs
// inside that transaction and works through it, so what it writes commits or
// rolls back with the change, and its error fails the change. An
// asynchronous listener ([Topic.Async]) runs after the change is committed:
// the emitter inserts one dispatch job in the transaction, and the job's
// worker runs every asynchronous listener of the topic. The job is in the
// transaction, so a change that rolls back is never announced, one made
// inside a caller's larger transaction is announced only when that commits,
// and a committed change is announced even if pear stops first.
//
// A listener that fails is retried by itself, from a job of its own, so one
// broken listener neither holds up the others nor makes them run twice. It
// can still run more than once for an event, and jobs run concurrently, so an
// asynchronous listener must be idempotent and must not depend on the order
// of events. It should do little: wake something, or insert a job of its own.
//
// Listeners are registered while pear is built, before it serves; nothing
// guards registration against concurrent emits.
package spaceevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/riverqueue/river"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/jobs"
)

var (
	// ErrNoQueue is returned by [Topic.Emit] when the topic has asynchronous
	// listeners and its dispatcher was built without a job queue.
	ErrNoQueue = errors.New("spaceevents: asynchronous listeners need a job queue")
	// ErrUnknownTopic is returned for a dispatch job whose topic this build
	// of pear doesn't have, such as one a later release inserted.
	ErrUnknownTopic = errors.New("spaceevents: unknown topic")
	// ErrUnknownListener is returned for a job retrying a listener this
	// build of pear doesn't have.
	ErrUnknownListener = errors.New("spaceevents: unknown listener")
)

// asyncListener is an asynchronous listener and the name its retries are
// stored under.
type asyncListener[E any] struct {
	name string
	run  func(ctx context.Context, e E) error
}

// Topic is where events of type E are emitted and listened for. Topics are
// the fields of a [Dispatcher].
type Topic[E any] struct {
	name  string
	queue *jobs.Queue
	sync  []func(ctx context.Context, tx *gorm.DB, e E) error
	async []asyncListener[E]
}

// Sync registers l to run inside the transaction of each event's change,
// after the listeners registered before it. tx is that transaction.
func (t *Topic[E]) Sync(l func(ctx context.Context, tx *gorm.DB, e E) error) {
	t.sync = append(t.sync, l)
}

// Async registers l to run after each event's change is committed. name
// identifies the listener among the topic's: it is stored in the job that
// retries l when it fails, so it must never be renamed.
func (t *Topic[E]) Async(name string, l func(ctx context.Context, e E) error) {
	t.async = append(t.async, asyncListener[E]{name: name, run: l})
}

// Emit announces e. tx is the transaction of the change e reports. The
// synchronous listeners run in order, and the first error stops them and is
// returned. Then, if the topic has asynchronous listeners, one dispatch job
// is inserted in tx.
func (t *Topic[E]) Emit(ctx context.Context, tx *gorm.DB, e E) error {
	for _, l := range t.sync {
		if err := l(ctx, tx, e); err != nil {
			return err
		}
	}
	if len(t.async) == 0 {
		return nil
	}
	if t.queue == nil {
		return fmt.Errorf("emit %s: %w", t.name, ErrNoQueue)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("emit %s: %w", t.name, err)
	}
	args := DispatchArgs{Topic: t.name, Event: raw}
	if _, err := t.queue.InsertTx(ctx, tx, args, nil); err != nil {
		return fmt.Errorf("emit %s: %w", t.name, err)
	}
	return nil
}

// dispatch decodes a stored event and hands it to the asynchronous
// listeners: to the one named listener when a job is retrying it, and
// otherwise to all of them. In the second case a listener that fails doesn't
// fail the job: it is handed a job of its own to be retried from, so the
// others, which succeeded, are not run again. Only if that job can't be
// inserted does the dispatch fail, and then every listener runs again.
func (t *Topic[E]) dispatch(ctx context.Context, listener string, raw json.RawMessage) error {
	var e E
	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("decode %s event: %w", t.name, err)
	}
	if listener != "" {
		for _, l := range t.async {
			if l.name == listener {
				return l.run(ctx, e)
			}
		}
		return fmt.Errorf("%w: %q on %s", ErrUnknownListener, listener, t.name)
	}
	var errs []error
	for _, l := range t.async {
		err := l.run(ctx, e)
		if err == nil {
			continue
		}
		if t.queue == nil {
			errs = append(errs, err)
			continue
		}
		retry := DispatchArgs{Topic: t.name, Listener: l.name, Event: raw}
		if _, insertErr := t.queue.Insert(ctx, retry, nil); insertErr != nil {
			errs = append(errs, err, fmt.Errorf("queue retry of %s: %w", l.name, insertErr))
		}
	}
	return errors.Join(errs...)
}

// Dispatcher holds pear's topics. Emitters and listeners share one.
type Dispatcher struct {
	SpaceCreated        Topic[SpaceCreated]
	PolicyChanged       Topic[PolicyChanged]
	SpaceDeleted        Topic[SpaceDeleted]
	RecordsWritten      Topic[RecordsWritten]
	RemoteWriteReported Topic[RemoteWriteReported]
	RemoteRecordsSynced Topic[RemoteRecordsSynced]
	WriterRemoved       Topic[WriterRemoved]
	AccessChanged       Topic[AccessChanged]

	// topics is each topic's dispatch, by the name stored in its jobs.
	topics map[string]func(ctx context.Context, listener string, raw json.RawMessage) error
}

// New returns a Dispatcher whose dispatch jobs go on queue, and registers
// their worker there, so it must be called before the queue runs. queue may
// be nil where nothing listens asynchronously, as in tests: [Topic.Emit] on
// a topic that has such a listener then fails with [ErrNoQueue].
func New(queue *jobs.Queue) *Dispatcher {
	d := &Dispatcher{
		topics: map[string]func(context.Context, string, json.RawMessage) error{},
	}
	// The names are stored in job rows: never rename one.
	addTopic(d, &d.SpaceCreated, queue, "space_created")
	addTopic(d, &d.PolicyChanged, queue, "policy_changed")
	addTopic(d, &d.SpaceDeleted, queue, "space_deleted")
	addTopic(d, &d.RecordsWritten, queue, "records_written")
	addTopic(d, &d.RemoteWriteReported, queue, "remote_write_reported")
	addTopic(d, &d.RemoteRecordsSynced, queue, "remote_records_synced")
	addTopic(d, &d.WriterRemoved, queue, "writer_removed")
	addTopic(d, &d.AccessChanged, queue, "access_changed")
	if queue != nil {
		jobs.AddWorker(queue, &dispatchWorker{dispatcher: d})
	}
	return d
}

func addTopic[E any](d *Dispatcher, t *Topic[E], queue *jobs.Queue, name string) {
	t.name = name
	t.queue = queue
	d.topics[name] = t.dispatch
}

// Dispatch hands the event args carries to the asynchronous listeners of the
// topic it names, or to the one listener it names. It is what the dispatch
// job's worker does.
func (d *Dispatcher) Dispatch(ctx context.Context, args DispatchArgs) error {
	dispatch, ok := d.topics[args.Topic]
	if !ok {
		// The job is retried, so an instance of the release that added the
		// topic can take it.
		return fmt.Errorf("%w: %q", ErrUnknownTopic, args.Topic)
	}
	return dispatch(ctx, args.Listener, args.Event)
}

// DispatchArgs is the dispatch job: one event to hand to the asynchronous
// listeners of its topic, or to one of them that failed on it before.
type DispatchArgs struct {
	// Topic is the topic's fixed name, such as "records_written".
	Topic string `json:"topic"`
	// Listener, when set, names the one listener the job is retrying.
	Listener string `json:"listener,omitempty"`
	// Event is the event's JSON.
	Event json.RawMessage `json:"event"`
}

// Kind implements [river.JobArgs].
func (DispatchArgs) Kind() string { return "space_event" }

// dispatchWorker is the River worker for [DispatchArgs].
type dispatchWorker struct {
	river.WorkerDefaults[DispatchArgs]

	dispatcher *Dispatcher
}

// Work implements [river.Worker].
func (w *dispatchWorker) Work(ctx context.Context, job *river.Job[DispatchArgs]) error {
	return w.dispatcher.Dispatch(ctx, job.Args)
}
