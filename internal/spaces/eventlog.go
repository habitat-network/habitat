package spaces

import (
	"context"
	"sync"
)

// EventSequencer numbers the event log's pending events. [Store] is the one
// in pear.
type EventSequencer interface {
	// SequenceEvents numbers the events committed before the call and
	// returns the log's head.
	SequenceEvents(ctx context.Context) (EventSeq, error)
}

// EventLog is what readers of the event log share in one process: a wake
// after each commit that adds an event, and one sequencing run for everyone
// who asks at once. A store's is [Store.Events].
//
// A wake carries nothing: woken readers read the log themselves, so there is
// no per-reader queue to fill up. Events committed by another pear instance
// wake nobody here, so readers also poll.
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

// Wake wakes every reader waiting at the head of the log. Whatever commits a
// change that adds an event calls it after the commit.
func (l *EventLog) Wake() {
	l.wakeMu.Lock()
	defer l.wakeMu.Unlock()
	close(l.wake)
	l.wake = make(chan struct{})
}

// Sequence numbers the events committed before the call and returns the
// log's head. Readers woken together share one run, since each needs the
// same events numbered before it reads.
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
	l.finished, l.head = run, head
	l.mu.Unlock()
	return head, nil
}
