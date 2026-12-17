package spaces

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// countingSequencer counts sequencing runs, and holds each one until
// released.
type countingSequencer struct {
	runs    atomic.Int64
	entered chan struct{}
	release chan struct{}
	err     error
}

func (l *countingSequencer) SequencePending(context.Context) (Sequenced, error) {
	n := l.runs.Add(1)
	l.entered <- struct{}{}
	<-l.release
	if l.err != nil {
		return Sequenced{}, l.err
	}
	return Sequenced{Head: EventSeq(n)}, nil
}

// lockedSequencer reports pending events it couldn't number for its first
// locked runs.
type lockedSequencer struct {
	locked int
}

func (l *lockedSequencer) SequencePending(context.Context) (Sequenced, error) {
	if l.locked > 0 {
		l.locked--
		return Sequenced{Locked: true}, nil
	}
	return Sequenced{Head: 1}, nil
}

// Nothing polls the log, so an event a run had to leave pending is numbered
// only if the listener that ran it is tried again: it fails until a run
// leaves nothing behind.
func TestEventLogListenerFailsWhileEventsAreLocked(t *testing.T) {
	log := NewEventLog(&lockedSequencer{locked: 1})
	require.ErrorIs(t, log.sequence(t.Context()), errEventsLocked)
	require.NoError(t, log.sequence(t.Context()))

	// Readers asking for the head are not failed by it.
	log = NewEventLog(&lockedSequencer{locked: 1})
	_, err := log.Sequence(t.Context())
	require.NoError(t, err)
}

// Readers that wake together share a run, but none is served by a run that
// was already in flight when it asked.
func TestEventLogSharesARunAmongWaiters(t *testing.T) {
	source := &countingSequencer{entered: make(chan struct{}, 16), release: make(chan struct{})}
	log := NewEventLog(source)
	ctx := t.Context()

	heads := make(chan EventSeq, 16)
	ask := func(wg *sync.WaitGroup) {
		wg.Go(func() {
			head, err := log.Sequence(ctx)
			if err == nil {
				heads <- head
			}
		})
	}
	var first, rest sync.WaitGroup
	ask(&first)
	<-source.entered // The first run is in flight.

	const waiters = 5
	for range waiters {
		ask(&rest)
	}
	// The waiters ask while the first run is still going.
	require.Eventually(t, func() bool {
		log.mu.Lock()
		defer log.mu.Unlock()
		return log.asking == waiters+1
	}, 5*time.Second, time.Millisecond)
	source.release <- struct{}{}
	first.Wait()
	require.Equal(t, EventSeq(1), <-heads)

	<-source.entered // One of the waiters runs for all of them.
	source.release <- struct{}{}
	rest.Wait()
	for range waiters {
		require.Equal(t, EventSeq(2), <-heads, "served by the run after they asked")
	}
	require.Equal(t, int64(2), source.runs.Load())
}

func TestEventLogDoesNotShareAnError(t *testing.T) {
	source := &countingSequencer{
		entered: make(chan struct{}, 16),
		release: make(chan struct{}, 16),
		err:     errors.New("boom"),
	}
	log := NewEventLog(source)
	source.release <- struct{}{}
	_, err := log.Sequence(t.Context())
	require.ErrorIs(t, err, source.err)

	source.err = nil
	source.release <- struct{}{}
	head, err := log.Sequence(t.Context())
	require.NoError(t, err)
	require.Equal(t, EventSeq(2), head)
}

func TestEventLogWakeClosesWait(t *testing.T) {
	log := NewEventLog(&countingSequencer{})
	wait := log.Wait()
	select {
	case <-wait:
		t.Fatal("woken before Wake")
	default:
	}
	log.Wake()
	<-wait
	select {
	case <-log.Wait():
		t.Fatal("the next Wait is already closed")
	default:
	}
}
