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
// A dispatch job is retried whole when a listener fails, and jobs run
// concurrently, so an asynchronous listener must be idempotent and must not
// depend on the order of events. It should do little: wake something, or
// insert a job of its own.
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
)

// Topic is where events of type E are emitted and listened for. Topics are
// the fields of a [Dispatcher].
type Topic[E any] struct {
	name  string
	queue *jobs.Queue
	sync  []func(ctx context.Context, tx *gorm.DB, e E) error
	async []func(ctx context.Context, e E) error
}

// Sync registers l to run inside the transaction of each event's change,
// after the listeners registered before it. tx is that transaction.
func (t *Topic[E]) Sync(l func(ctx context.Context, tx *gorm.DB, e E) error) {
	t.sync = append(t.sync, l)
}

// Async registers l to run after each event's change is committed.
func (t *Topic[E]) Async(l func(ctx context.Context, e E) error) {
	t.async = append(t.async, l)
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

// dispatch decodes a stored event and runs the asynchronous listeners. Every
// listener runs even if one fails, so one that keeps failing doesn't starve
// the others.
func (t *Topic[E]) dispatch(ctx context.Context, raw json.RawMessage) error {
	var e E
	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("decode %s event: %w", t.name, err)
	}
	var errs []error
	for _, l := range t.async {
		if err := l(ctx, e); err != nil {
			errs = append(errs, err)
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
	topics map[string]func(ctx context.Context, raw json.RawMessage) error
}

// New returns a Dispatcher whose dispatch jobs go on queue, and registers
// their worker there, so it must be called before the queue runs. queue may
// be nil where nothing listens asynchronously, as in tests: [Topic.Emit] on
// a topic that has such a listener then fails with [ErrNoQueue].
func New(queue *jobs.Queue) *Dispatcher {
	d := &Dispatcher{topics: map[string]func(context.Context, json.RawMessage) error{}}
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

// Dispatch runs the asynchronous listeners of the topic args names with the
// event args carries. It is what the dispatch job's worker does.
func (d *Dispatcher) Dispatch(ctx context.Context, args DispatchArgs) error {
	dispatch, ok := d.topics[args.Topic]
	if !ok {
		// The job is retried, so an instance of the release that added the
		// topic can take it.
		return fmt.Errorf("%w: %q", ErrUnknownTopic, args.Topic)
	}
	return dispatch(ctx, args.Event)
}

// DispatchArgs is the dispatch job: one event to hand to the asynchronous
// listeners of its topic.
type DispatchArgs struct {
	// Topic is the topic's fixed name, such as "records_written".
	Topic string `json:"topic"`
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
