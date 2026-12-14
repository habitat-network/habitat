package spacestream

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spaces"
)

// countingLog is a Source that counts sequencing runs, and holds each one
// until released.
type countingLog struct {
	Source
	runs    atomic.Int64
	entered chan struct{}
	release chan struct{}
	err     error
}

func (l *countingLog) SequenceEvents(context.Context) (spaces.EventSeq, error) {
	n := l.runs.Add(1)
	l.entered <- struct{}{}
	<-l.release
	return spaces.EventSeq(n), l.err
}

// Streams that wake together share a run, but none is served by a run that
// was already in flight when it asked.
func TestSequencerSharesARunAmongWaiters(t *testing.T) {
	log := &countingLog{entered: make(chan struct{}, 16), release: make(chan struct{})}
	q := &sequencer{source: log}
	ctx := t.Context()

	heads := make(chan spaces.EventSeq, 16)
	ask := func(wg *sync.WaitGroup) {
		wg.Go(func() {
			head, err := q.sequence(ctx)
			if err == nil {
				heads <- head
			}
		})
	}
	var first, rest sync.WaitGroup
	ask(&first)
	<-log.entered // The first run is in flight.

	const waiters = 5
	for range waiters {
		ask(&rest)
	}
	// The waiters ask while the first run is still going.
	require.Eventually(t, func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.asking == waiters+1
	}, 5*time.Second, time.Millisecond)
	log.release <- struct{}{}
	first.Wait()
	require.Equal(t, spaces.EventSeq(1), <-heads)

	<-log.entered // One of the waiters runs for all of them.
	log.release <- struct{}{}
	rest.Wait()
	for range waiters {
		require.Equal(t, spaces.EventSeq(2), <-heads, "served by the run after they asked")
	}
	require.Equal(t, int64(2), log.runs.Load())
}

func TestSequencerDoesNotShareAnError(t *testing.T) {
	log := &countingLog{
		entered: make(chan struct{}, 16),
		release: make(chan struct{}, 16),
		err:     errors.New("boom"),
	}
	q := &sequencer{source: log}
	log.release <- struct{}{}
	_, err := q.sequence(t.Context())
	require.ErrorIs(t, err, log.err)

	log.err = nil
	log.release <- struct{}{}
	head, err := q.sequence(t.Context())
	require.NoError(t, err)
	require.Equal(t, spaces.EventSeq(2), head)
}
