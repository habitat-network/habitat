package source

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func at(h, m int) time.Time { return time.Date(2026, 12, 14, h, m, 0, 0, time.UTC) }

func TestWindowSlicesOldestFirstWithLookback(t *testing.T) {
	w := Window{Step: time.Hour, Lookback: 30 * time.Minute}
	got := slices.Collect(w.Slices(at(10, 0), at(12, 10)))
	require.Equal(t, []Slice{
		{at(9, 30), at(10, 30)},
		{at(10, 30), at(11, 30)},
		{at(11, 30), at(12, 10)},
	}, got)
}

func TestWindowStartFloorsTheCursor(t *testing.T) {
	w := Window{Start: at(9, 45), Step: time.Hour, Lookback: 30 * time.Minute}
	got := slices.Collect(w.Slices(at(10, 0), at(10, 30)))
	require.Equal(t, []Slice{{at(9, 45), at(10, 30)}}, got)
}

func TestWindowZeroCursorStartsAtStart(t *testing.T) {
	w := Window{Start: at(9, 0), Step: time.Hour, Lookback: time.Hour}
	got := slices.Collect(w.Slices(time.Time{}, at(10, 30)))
	require.Equal(t, []Slice{{at(9, 0), at(10, 0)}, {at(10, 0), at(10, 30)}}, got)
}

func TestWindowEmptyWhenCursorIsNow(t *testing.T) {
	w := Window{Step: time.Hour}
	require.Empty(t, slices.Collect(w.Slices(at(12, 0), at(12, 0))))
}

func TestWindowEndCapsAndZeroStepIsOneSlice(t *testing.T) {
	w := Window{Start: at(9, 0), End: at(11, 0)}
	got := slices.Collect(w.Slices(time.Time{}, at(15, 0)))
	require.Equal(t, []Slice{{at(9, 0), at(11, 0)}}, got)
}

func TestWindowEndInFutureIsCappedAtNow(t *testing.T) {
	w := Window{Start: at(9, 0), End: at(20, 0), Step: time.Hour}
	got := slices.Collect(w.Slices(time.Time{}, at(10, 30)))
	require.Equal(t, []Slice{{at(9, 0), at(10, 0)}, {at(10, 0), at(10, 30)}}, got)
}

func TestWindowStopsEarlyWhenConsumerBreaks(t *testing.T) {
	w := Window{Start: at(0, 0), Step: time.Hour}
	n := 0
	for range w.Slices(time.Time{}, at(12, 0)) {
		n++
		if n == 2 {
			break
		}
	}
	require.Equal(t, 2, n)
}

type memCP struct {
	m    map[string]time.Time
	sets []time.Time
	pass string
}

func (c *memCP) Checkpoint(_ context.Context, pass, scope string, out any) (bool, error) {
	v, ok := c.m[pass+"/"+scope]
	if ok {
		*(out.(*time.Time)) = v
	}
	return ok, nil
}

func (c *memCP) SetCheckpoint(_ context.Context, pass, scope string, value any) error {
	if c.m == nil {
		c.m = map[string]time.Time{}
	}
	c.pass = pass
	c.m[pass+"/"+scope] = value.(time.Time)
	c.sets = append(c.sets, value.(time.Time))
	return nil
}

func TestRunWindowCheckpointsEachSlice(t *testing.T) {
	cp := &memCP{m: map[string]time.Time{"full/room": at(10, 0)}}
	w := Window{Step: time.Hour, Lookback: 30 * time.Minute}
	boom := errors.New("boom")
	var ran []Slice
	err := RunWindow(
		t.Context(),
		cp,
		"full",
		"room",
		w,
		at(12, 10),
		func(_ context.Context, s Slice) error {
			ran = append(ran, s)
			if len(ran) == 2 {
				return boom
			}
			return nil
		},
	)
	require.ErrorIs(t, err, boom)
	require.Equal(t, at(10, 30), cp.m["full/room"], "checkpoint is the end of slice 1")

	ran = nil
	require.NoError(
		t,
		RunWindow(
			t.Context(),
			cp,
			"full",
			"room",
			w,
			at(12, 10),
			func(_ context.Context, s Slice) error {
				ran = append(ran, s)
				return nil
			},
		),
	)
	require.Equal(
		t,
		[]Slice{{at(10, 0), at(11, 0)}, {at(11, 0), at(12, 0)}, {at(12, 0), at(12, 10)}},
		ran,
		"resumes at slice 2 minus lookback",
	)
	require.Equal(t, at(12, 10), cp.m["full/room"])
	require.Equal(t, "full", cp.pass)
}

func TestRunWindowNeverMovesBack(t *testing.T) {
	cp := &memCP{m: map[string]time.Time{"full/": at(12, 0)}}
	// Lookback re-reads from 11:00, but the checkpoint must stay at 12:00
	// until a slice ends after it.
	w := Window{Step: time.Hour, Lookback: time.Hour}
	require.NoError(
		t,
		RunWindow(
			t.Context(),
			cp,
			"full",
			"",
			w,
			at(12, 0),
			func(context.Context, Slice) error { return nil },
		),
	)
	for _, v := range cp.sets {
		require.False(t, v.Before(at(12, 0)), "saved %v", v)
	}
	require.Equal(t, at(12, 0), cp.m["full/"])
}

func TestRunWindowNothingToDoSavesNothing(t *testing.T) {
	cp := &memCP{m: map[string]time.Time{"full/": at(12, 0)}}
	require.NoError(t, RunWindow(t.Context(), cp, "full", "", Window{Step: time.Hour}, at(12, 0),
		func(context.Context, Slice) error { t.Fatal("called"); return nil }))
	require.Empty(t, cp.sets)
}

func TestRunWindowStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cp := &memCP{}
	w := Window{Start: at(0, 0), Step: time.Hour}
	n := 0
	err := RunWindow(ctx, cp, "full", "", w, at(5, 0), func(context.Context, Slice) error {
		n++
		cancel()
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, n)
	require.Equal(t, at(1, 0), cp.m["full/"])
}

func TestStopAt(t *testing.T) {
	stop := StopAt(at(10, 0), 30*time.Minute)
	require.False(t, stop(at(11, 0)))
	require.False(t, stop(at(9, 30)), "exactly cursor minus lookback is kept")
	require.True(t, stop(at(9, 29)))
}

func TestWindowNegativeLookbackIsZero(t *testing.T) {
	w := Window{Step: time.Hour, Lookback: -time.Hour}
	got := slices.Collect(w.Slices(at(10, 0), at(10, 30)))
	require.Equal(t, []Slice{{at(10, 0), at(10, 30)}}, got)
}

func TestWindowNoStartNoCursor(t *testing.T) {
	w := Window{Step: time.Hour}
	require.Empty(t, slices.Collect(w.Slices(time.Time{}, at(10, 0))))
	err := RunWindow(
		t.Context(),
		&memCP{},
		"full",
		"",
		w,
		at(10, 0),
		func(context.Context, Slice) error {
			t.Fatal("called")
			return nil
		},
	)
	require.ErrorIs(t, err, ErrNoStart)
}

func TestWindowMaxSlicesBoundsWork(t *testing.T) {
	w := Window{Start: at(0, 0), Step: time.Hour, MaxSlices: 3}
	require.Len(t, slices.Collect(w.Slices(time.Time{}, at(12, 0))), 3)

	cp := &memCP{}
	n := 0
	err := RunWindow(
		t.Context(),
		cp,
		"full",
		"",
		w,
		at(12, 0),
		func(context.Context, Slice) error { n++; return nil },
	)
	require.ErrorIs(t, err, ErrMoreSlices)
	require.Equal(t, 3, n)
	require.Equal(t, at(3, 0), cp.m["full/"])

	// Exactly MaxSlices of work left is not "more".
	require.NoError(
		t,
		RunWindow(
			t.Context(),
			cp,
			"full",
			"",
			w,
			at(6, 0),
			func(context.Context, Slice) error { return nil },
		),
	)
	require.Equal(t, at(6, 0), cp.m["full/"])
}

func TestWindowDefaultMaxSlicesApplies(t *testing.T) {
	w := Window{Start: at(0, 0), Step: time.Second}
	got := 0
	for range w.Slices(time.Time{}, at(0, 0).Add(24*time.Hour)) {
		got++
	}
	require.Equal(t, DefaultMaxSlices, got)
}

func TestRunWindowErrStopEndsCleanly(t *testing.T) {
	cp := &memCP{}
	w := Window{Start: at(0, 0), Step: time.Hour}
	n := 0
	err := RunWindow(t.Context(), cp, "full", "", w, at(5, 0), func(context.Context, Slice) error {
		n++
		if n == 3 {
			return ErrStop
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, at(2, 0), cp.m["full/"], "the stopped slice is not saved")
}

func TestRunWindowClockWentBack(t *testing.T) {
	cp := &memCP{m: map[string]time.Time{"full/": at(12, 0)}}
	w := Window{Step: time.Hour, Lookback: 2 * time.Hour}
	require.NotPanics(t, func() {
		require.NoError(
			t,
			RunWindow(
				t.Context(),
				cp,
				"full",
				"",
				w,
				at(11, 0),
				func(context.Context, Slice) error { return nil },
			),
		)
	})
	require.Equal(t, at(12, 0), cp.m["full/"])
	for _, v := range cp.sets {
		require.False(t, v.Before(at(12, 0)))
	}
}

func TestWindowSliceDoneHookEndsRunCleanly(t *testing.T) {
	cp := &memCP{}
	calls := 0
	w := Window{
		Start:     at(0, 0),
		Step:      time.Hour,
		SliceDone: func() bool { calls++; return calls == 3 },
	}
	n := 0
	err := RunWindow(
		t.Context(),
		cp,
		"full",
		"",
		w,
		at(5, 0),
		func(context.Context, Slice) error { n++; return nil },
	)
	require.NoError(t, err)
	require.Equal(t, 2, n, "the hook is asked before each slice, and stops it before its work")
	require.Equal(t, at(2, 0), cp.m["full/"])
}

func TestWindowMaxSlicesIsAnErrorEvenWithHook(t *testing.T) {
	w := Window{
		Start:     at(0, 0),
		Step:      time.Hour,
		MaxSlices: 2,
		SliceDone: func() bool { return false },
	}
	err := RunWindow(
		t.Context(),
		&memCP{},
		"full",
		"",
		w,
		at(9, 0),
		func(context.Context, Slice) error { return nil },
	)
	require.ErrorIs(t, err, ErrMoreSlices)
}
