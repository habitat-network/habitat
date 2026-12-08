package spacestream

import (
	"context"
	"sync"

	"github.com/habitat-network/habitat/internal/spaces"
)

// sequencer runs the log's sequencing once for all the streams that ask at
// the same time. Every stream at the head wakes on the same write and needs
// it numbered before reading; without this each would run the sequencer for
// itself.
//
// A caller is served by a run that started after it asked, never by one
// already in flight, which may have looked for pending events before the
// caller's write committed.
type sequencer struct {
	source Source

	// running is held for a whole run, so runs don't overlap.
	running sync.Mutex

	mu sync.Mutex
	// started counts runs begun, and finished is the count as of the latest
	// run that succeeded, whose head is kept for the callers it covers.
	started, finished uint64
	head              spaces.EventSeq
	// asking counts the calls in progress.
	asking int
}

// sequence numbers the events written before the call and returns the log's
// head.
func (q *sequencer) sequence(ctx context.Context) (spaces.EventSeq, error) {
	q.mu.Lock()
	asked := q.started
	q.asking++
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.asking--
		q.mu.Unlock()
	}()

	q.running.Lock()
	defer q.running.Unlock()
	q.mu.Lock()
	if q.finished > asked {
		// A run that began after this call asked has finished.
		head := q.head
		q.mu.Unlock()
		return head, nil
	}
	q.started++
	run := q.started
	q.mu.Unlock()

	head, err := q.source.SequenceEvents(ctx)
	if err != nil {
		// Not shared: it may be this caller's own cancellation.
		return 0, err
	}
	q.mu.Lock()
	q.finished, q.head = run, head
	q.mu.Unlock()
	return head, nil
}
