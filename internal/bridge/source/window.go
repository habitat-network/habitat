package source

import (
	"context"
	"errors"
	"iter"
	"time"
)

var (
	// ErrNoStart: a window with neither a Start nor a cursor would walk from
	// the year 1.
	ErrNoStart = errors.New("source: window has no start and no cursor")
	// ErrMoreSlices is returned by [RunWindow] when it did MaxSlices slices
	// and more remain. Everything done is checkpointed. The caller must
	// return this error (the host retries the pass with backoff, resuming
	// from the checkpoint) and must NEVER turn it into a nil return: from a
	// content pass that is "the pass finished", and after a full crawl the
	// host sweeps what it did not see. Returning nil is safe only after the
	// kit's SliceDone has returned true (an immediate resume); at MaxSlices
	// it usually has not, so return the error:
	//
	//	if err := source.RunWindow(...); err != nil { return err }
	ErrMoreSlices = errors.New("source: more window slices remain")
	// ErrStop is returned by a RunWindow callback, before it does any work
	// for its slice, to end the run with nil. Return it only after the kit's
	// SliceDone returned true: the host resumes the pass because the slice
	// was marked, and the connector then returns nil. Without that mark, a
	// nil return from a content pass means "finished" (after a full crawl
	// the host sweeps).
	// Prefer [Window].SliceDone, which does exactly this:
	//
	//	if k.SliceDone() { return source.ErrStop } // in fn, before the work
	ErrStop = errors.New("source: stop window run")
)

// DefaultMaxSlices bounds one [RunWindow] call (and [Window.Slices]) when
// Window.MaxSlices is zero.
const DefaultMaxSlices = 10000

// Window describes a span of time a connector walks in slices, for sources
// that list by time (history, audit logs, newest-first feeds).
type Window struct {
	// Start is the earliest time to read. It must be set unless there is a
	// cursor: with neither, no slices are produced ([ErrNoStart] from
	// [RunWindow]).
	Start time.Time
	// End is the latest time to read; zero, or after now, means now.
	End time.Time
	// Step is the length of a slice; zero or less makes one slice of the
	// whole span.
	Step time.Duration
	// Lookback is re-read before the cursor, to catch items the source
	// indexes late. Handling must be idempotent.
	// Negative is treated as zero.
	Lookback time.Duration
	// MaxSlices bounds the slices of one call; zero means
	// [DefaultMaxSlices].
	MaxSlices int
	// SliceDone, when set, is the kit's SliceDone method (k.SliceDone). It
	// is asked before each slice; when it returns true, RunWindow returns
	// nil without running that slice: the kit has marked the slice, so the
	// host resumes the pass from the checkpoint. The connector returns nil
	// at once, doing nothing more: in a connector that walks one window per
	// scope, the caller asks k.SliceDone() again after RunWindow returns
	// nil, before it moves to the next scope.
	SliceDone func() bool
}

// Slice is a half-open span [From, To).
type Slice struct{ From, To time.Time }

// Slices yields the slices still to read, oldest first: from
// max(Start, cursor-Lookback) (from Start when the cursor is zero) to End or
// now. To is exclusive; the last slice ends at End or now rather than at a
// Step boundary. Nothing is yielded when the span is empty, when there is
// neither Start nor cursor, or past MaxSlices slices.
func (w Window) Slices(cursor, now time.Time) iter.Seq[Slice] {
	return func(yield func(Slice) bool) {
		n := 0
		for s := range w.all(cursor, now) {
			if n >= w.maxSlices() {
				return
			}
			n++
			if !yield(s) {
				return
			}
		}
	}
}

func (w Window) maxSlices() int {
	if w.MaxSlices <= 0 {
		return DefaultMaxSlices
	}
	return w.MaxSlices
}

// all is Slices without the MaxSlices bound.
func (w Window) all(cursor, now time.Time) iter.Seq[Slice] {
	return func(yield func(Slice) bool) {
		if w.Start.IsZero() && cursor.IsZero() {
			return
		}
		end := w.End
		if end.IsZero() || end.After(now) {
			end = now
		}
		from := w.Start
		if !cursor.IsZero() {
			if c := cursor.Add(-max(w.Lookback, 0)); c.After(from) {
				from = c
			}
		}
		for from.Before(end) {
			to := end
			if w.Step > 0 {
				if t := from.Add(w.Step); t.Before(end) {
					to = t
				}
			}
			if !yield(Slice{From: from, To: to}) {
				return
			}
			from = to
		}
	}
}

// Checkpointer is the kit's checkpoint surface: (*bridge.KitState)
// Checkpoint and SetCheckpoint. A pass may not contain "/".
type Checkpointer interface {
	Checkpoint(ctx context.Context, pass, scope string, out any) (bool, error)
	SetCheckpoint(ctx context.Context, pass, scope string, value any) error
}

// RunWindow walks w in slices, calling fn for each, and saves the checkpoint
// (a time.Time, the end of the slice) in pass and scope after each fn that
// returns nil. A failed fn leaves the checkpoint at the last completed slice,
// so a rerun resumes at the failed slice minus Lookback. The checkpoint never
// moves backwards, however much Lookback re-reads.
//
// What a connector must save and when: a full crawl must pass
// bridge.FullCrawlPass as pass: the host counts a crawl's touches only up to
// the last saved FullCrawlPass checkpoint, and clears those checkpoints when a
// crawl's attempt ends. A prune passes bridge.PrunePass, which the host
// clears when the prune ends. An incremental crawl uses a pass name of its
// own and keeps the checkpoint between runs: it is its cursor. fn must have
// touched (or failed) everything in its slice before it returns, because the
// checkpoint after it says the slice is done. A connector that ends a slice
// early returns from RunWindow's caller after a checkpoint; the host resumes
// it and RunWindow continues from the saved time.
//
// Ending a slice early is safe only through the kit's SliceDone: from a
// content pass a nil return WITHOUT it means "the pass finished", and after a
// full crawl the host sweeps everything not seen. Set [Window].SliceDone to
// k.SliceDone, or return [ErrStop] from fn only after k.SliceDone() returned
// true; RunWindow then returns nil without saving that slice, and the
// connector returns nil (the host resumes). Any other early end must be an
// error:
//
//	w.SliceDone = k.SliceDone
//	if err := source.RunWindow(ctx, k.State(), bridge.FullCrawlPass, room, w, now, fn); err != nil {
//	    return err // includes ErrMoreSlices: retried with backoff, never nil
//	}
//
// ErrStop and the hook do not save the slice they stop before. fn can be
// interrupted mid-slice only through ctx, which leaves the slice unsaved and
// returns the context's error. One call does at most MaxSlices slices, then
// returns [ErrMoreSlices].
func RunWindow(ctx context.Context, cp Checkpointer, pass, scope string, w Window, now time.Time,
	fn func(ctx context.Context, s Slice) error) error {
	var cursor time.Time
	ok, err := cp.Checkpoint(ctx, pass, scope, &cursor)
	if err != nil {
		return err
	}
	if !ok && w.Start.IsZero() {
		return ErrNoStart
	}
	done := 0
	for s := range w.all(cursor, now) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w.SliceDone != nil && w.SliceDone() {
			return nil
		}
		if done >= w.maxSlices() {
			return ErrMoreSlices
		}
		if err := fn(ctx, s); err != nil {
			if errors.Is(err, ErrStop) {
				return nil
			}
			return err
		}
		done++
		if !s.To.After(cursor) {
			continue
		}
		if err := cp.SetCheckpoint(ctx, pass, scope, s.To); err != nil {
			return err
		}
		cursor = s.To
	}
	return nil
}

// StopAt is for newest-first feeds: it reports true once an item last updated
// at updated is older than cursor minus lookback, after which the rest of the
// feed is older still and can be skipped.
func StopAt(cursor time.Time, lookback time.Duration) func(updated time.Time) bool {
	floor := cursor.Add(-lookback)
	return func(updated time.Time) bool { return updated.Before(floor) }
}
