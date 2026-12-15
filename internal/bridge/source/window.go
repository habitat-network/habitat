package source

import (
	"context"
	"iter"
	"time"
)

// Window describes a span of time a connector walks in slices, for sources
// that list by time (history, audit logs, newest-first feeds).
type Window struct {
	// Start is the earliest time to read. Zero means no floor (the first
	// slice then starts at Start, which is the zero time: set it).
	Start time.Time
	// End is the latest time to read; zero, or after now, means now.
	End time.Time
	// Step is the length of a slice; zero or less makes one slice of the
	// whole span.
	Step time.Duration
	// Lookback is re-read before the cursor, to catch items the source
	// indexes late. Handling must be idempotent.
	Lookback time.Duration
}

// Slice is a half-open span [From, To).
type Slice struct{ From, To time.Time }

// Slices yields the slices still to read, oldest first: from
// max(Start, cursor-Lookback) (from Start when the cursor is zero) to End or
// now. To is exclusive; the last slice ends at End or now rather than at a
// Step boundary. Nothing is yielded when the span is empty.
func (w Window) Slices(cursor, now time.Time) iter.Seq[Slice] {
	return func(yield func(Slice) bool) {
		end := w.End
		if end.IsZero() || end.After(now) {
			end = now
		}
		from := w.Start
		if !cursor.IsZero() {
			if c := cursor.Add(-w.Lookback); c.After(from) {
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
// crawl ends partial. fn must have touched (or failed) everything in its
// slice before it returns, because the checkpoint after it says the slice is
// done. A connector that ends a crawl slice early returns from RunWindow's
// caller after a checkpoint; the host resumes it and RunWindow continues from
// the saved time. Incremental passes use their own pass name and keep the
// checkpoint between runs.
func RunWindow(ctx context.Context, cp Checkpointer, pass, scope string, w Window, now time.Time,
	fn func(ctx context.Context, s Slice) error) error {
	var cursor time.Time
	if _, err := cp.Checkpoint(ctx, pass, scope, &cursor); err != nil {
		return err
	}
	for s := range w.Slices(cursor, now) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(ctx, s); err != nil {
			return err
		}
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
