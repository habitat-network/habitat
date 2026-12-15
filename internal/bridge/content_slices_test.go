package bridge_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
)

func TestSliceDoneAsksWhetherAccessWaits(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	var asked atomic.Int32
	var answer, fail atomic.Bool
	waiting := func(ctx context.Context) (bool, error) {
		asked.Add(1)
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if fail.Load() {
			return false, errors.New("queue unreachable")
		}
		return answer.Load(), nil
	}
	// sliced is a prune's kit: PrunePass is its tally pass.
	sliced := func(every time.Duration) *bridge.Kit {
		asked.Store(0)
		k := env.Kit().WithSliceDeadline(time.Now().Add(time.Hour))
		k.PreemptWhen(ctx, waiting, every)
		k.SetTallyPass(bridge.PrunePass)
		return k
	}

	t.Run("not before the run saved progress", func(t *testing.T) {
		answer.Store(true)
		k := sliced(0)
		require.False(t, k.SliceDone(), "a slice with nothing saved does not yield")
		require.Zero(t, asked.Load())
		require.NoError(t, k.State().SetCheckpoint(ctx, bridge.PrunePass, "", "x"))
		require.True(t, k.SliceDone())
		require.Equal(t, int32(1), asked.Load())
		answer.Store(false)
		require.True(t, k.SliceDone(), "once told, the slice stays over")
		require.Equal(t, int32(1), asked.Load())
	})
	t.Run("a tally checkpoint is progress before the first ask", func(t *testing.T) {
		answer.Store(true)
		k := sliced(0)
		require.NoError(t, k.State().SetCheckpoint(ctx, bridge.PrunePass, "", "x"))
		require.True(t, k.SliceDone())
	})
	t.Run("setup writes before the first ask are not progress", func(t *testing.T) {
		answer.Store(true)
		k := sliced(0)
		require.NoError(t, k.State().Set(ctx, "setup", 1))
		require.NoError(t, k.State().SetCheckpoint(ctx, "other", "", "x"))
		require.False(t, k.SliceDone(), "nothing resumable was saved")
		require.Zero(t, asked.Load())
		// A cursor saved after the first ask is the work since then.
		require.NoError(t, k.State().Set(ctx, "cursor", "c1"))
		require.True(t, k.SliceDone())
	})
	t.Run("at most once per interval", func(t *testing.T) {
		answer.Store(false)
		k := sliced(time.Hour)
		require.NoError(t, k.State().SetCheckpoint(ctx, bridge.PrunePass, "", "x"))
		require.False(t, k.SliceDone())
		answer.Store(true)
		for range 5 {
			require.False(t, k.SliceDone(), "not asked again within the interval")
		}
		require.Equal(t, int32(1), asked.Load())
	})
	t.Run("a failed question is nobody waiting", func(t *testing.T) {
		fail.Store(true)
		defer fail.Store(false)
		k := sliced(0)
		require.NoError(t, k.State().SetCheckpoint(ctx, bridge.PrunePass, "", "x"))
		require.False(t, k.SliceDone())
		require.Equal(t, int32(1), asked.Load())
	})
	t.Run("the question runs in the run's context", func(t *testing.T) {
		answer.Store(true)
		asked.Store(0)
		runCtx, cancel := context.WithCancel(ctx)
		cancel()
		k := env.Kit().WithSliceDeadline(time.Now().Add(time.Hour))
		k.PreemptWhen(runCtx, waiting, 0)
		k.SetTallyPass(bridge.PrunePass)
		require.NoError(t, k.State().SetCheckpoint(ctx, bridge.PrunePass, "", "x"))
		require.False(t, k.SliceDone(), "a run whose context ended asks nothing of use")
		require.Equal(t, int32(1), asked.Load())
	})
	t.Run("a kit with no slice deadline never asks", func(t *testing.T) {
		answer.Store(true)
		asked.Store(0)
		k := env.Kit()
		k.PreemptWhen(ctx, waiting, 0)
		k.SetTallyPass(bridge.PrunePass)
		require.NoError(t, k.State().SetCheckpoint(ctx, bridge.PrunePass, "", "x"))
		require.False(t, k.SliceDone())
		require.Zero(t, asked.Load())
	})
}

func TestStaleRunningJobIsNotWaiting(t *testing.T) {
	now := time.Now()
	job := func(state rivertype.JobState, scheduled, attempted time.Duration) *rivertype.JobRow {
		at := now.Add(attempted)
		return &rivertype.JobRow{State: state, ScheduledAt: now.Add(scheduled), AttemptedAt: &at}
	}
	for _, tc := range []struct {
		name string
		jobs []*rivertype.JobRow
		want bool
	}{
		{"none", nil, false},
		{"available", []*rivertype.JobRow{job(rivertype.JobStateAvailable, 0, 0)}, true},
		{"running", []*rivertype.JobRow{job(rivertype.JobStateRunning, -time.Minute, -time.Minute)}, true},
		{"running past its timeout", []*rivertype.JobRow{
			job(rivertype.JobStateRunning, -2*time.Hour, -2*time.Hour),
		}, false},
		{"a stale running row hides nothing behind it", []*rivertype.JobRow{
			job(rivertype.JobStateRunning, -2*time.Hour, -2*time.Hour),
			job(rivertype.JobStateScheduled, 20*time.Second, 0),
		}, true},
		{"scheduled soon", []*rivertype.JobRow{job(rivertype.JobStateScheduled, 30*time.Second, 0)}, true},
		{"scheduled late", []*rivertype.JobRow{job(rivertype.JobStateRetryable, time.Hour, 0)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, bridge.FirstWaiting(tc.jobs, now))
		})
	}
}

func TestContentIsNotStarvedByWaitingAccess(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Hour),
		bridge.WithAccessCheckEvery(0))
	ctx, id := t.Context(), h.env.Conn.ID
	// An identity job is always due: one is queued and never leaves.
	identity := bridge.IdentityArgs{Connection: id, Principal: bridge.Principal{
		Kind: bridge.PrincipalEmail, Value: "ana@acme.test",
	}}
	_, err := h.queue.Insert(ctx, identity, nil)
	require.NoError(t, err)

	// The prune has three units, one checkpoint each.
	h.stub.onPrune = func(ctx context.Context, k *bridge.Kit) error {
		var done int
		if _, err := k.State().Checkpoint(ctx, bridge.PrunePass, "", &done); err != nil {
			return err
		}
		for ; done < 3; done++ {
			if err := k.State().SetCheckpoint(ctx, bridge.PrunePass, "", done+1); err != nil {
				return err
			}
			if k.SliceDone() {
				return nil
			}
		}
		return nil
	}
	var gated, slices int
	for runs := 0; ; runs++ {
		require.Less(t, runs, 12, "the prune never finished while access work waited")
		err := h.run(bridge.PruneArgs{Connection: id})
		if err == nil {
			break
		}
		if snoozedFor(t, err) > 0 {
			// It waited for the access work, which runs now.
			gated++
			require.NoError(t, h.run(identity))
			continue
		}
		slices++
	}
	require.NotNil(t, h.conn(id).LastPruneAt)
	require.Positive(t, gated, "the waiting access work went first")
	require.Equal(t, 3, slices, "each slice did one unit before it yielded")
	require.Equal(t, 4, gated, "every run that held the lock waited at the gate once first")
	require.Equal(t, 4, h.stub.count("prune"), "three slices, then the end")
}

func TestAccessPreemptsContentPasses(t *testing.T) {
	for _, pass := range []string{"crawl", "prune", "full"} {
		t.Run(pass, func(t *testing.T) {
			h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Hour),
				bridge.WithAccessCheckEvery(0))
			id := h.env.Conn.ID
			hook := func(ctx context.Context, k *bridge.Kit) error {
				require.False(t, k.SliceDone(), "nobody waits")
				_, err := h.queue.Insert(ctx, bridge.AccessArgs{Connection: id}, nil)
				require.NoError(t, err)
				require.False(t, k.SliceDone(), "a slice yields only once it saved progress")
				require.NoError(t, k.State().SetCheckpoint(ctx, "p", "", 1))
				require.True(t, k.SliceDone(), "an access sync waits")
				return nil
			}
			var args bridge.JobArgs
			switch pass {
			case "crawl":
				args, h.stub.onCrawl = bridge.CrawlArgs{Connection: id}, hook
			case "prune":
				args, h.stub.onPrune = bridge.PruneArgs{Connection: id}, hook
			default:
				args, h.stub.onFull = bridge.FullArgs{Connection: id}, hook
			}
			require.Zero(t, snoozedFor(t, h.run(args)),
				"a slice that yields to access runs again at once")
			conn := h.conn(id)
			require.Nil(t, conn.LastCrawlAt)
			require.Nil(t, conn.LastPruneAt)
			require.Nil(t, conn.LastFullAt)
			require.Equal(t, 30*time.Second, snoozedFor(t, h.run(args)),
				"the next slice waits for the access sync")
			require.Equal(t, 1, h.stub.count(pass))
		})
	}
}

func TestWhichJobsPreemptContent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    func(id bridge.ConnectionID) river.JobArgs
		opts    *river.InsertOpts
		preempt bool
	}{
		{"an access sync", func(id bridge.ConnectionID) river.JobArgs {
			return bridge.AccessArgs{Connection: id}
		}, nil, true},
		{"an identity job", func(id bridge.ConnectionID) river.JobArgs {
			return bridge.IdentityArgs{Connection: id, Principal: bridge.Principal{
				Kind: bridge.PrincipalEmail, Value: "ana@acme.test",
			}}
		}, nil, true},
		{"an access sync that found the lock busy", func(id bridge.ConnectionID) river.JobArgs {
			return bridge.AccessArgs{Connection: id}
		}, &river.InsertOpts{ScheduledAt: time.Now().Add(30 * time.Second)}, true},
		{"an access sync snoozed for an hour", func(id bridge.ConnectionID) river.JobArgs {
			return bridge.AccessArgs{Connection: id}
		}, &river.InsertOpts{ScheduledAt: time.Now().Add(time.Hour)}, false},
		{"another connection's access sync", func(bridge.ConnectionID) river.JobArgs {
			return bridge.AccessArgs{Connection: "other"}
		}, nil, false},
		{"another content pass", func(id bridge.ConnectionID) river.JobArgs {
			return bridge.FullArgs{Connection: id}
		}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Hour),
				bridge.WithAccessCheckEvery(0))
			id := h.env.Conn.ID
			var done bool
			h.stub.onPrune = func(ctx context.Context, k *bridge.Kit) error {
				_, err := h.queue.Insert(ctx, tc.args(id), tc.opts)
				require.NoError(t, err)
				require.NoError(t, k.State().SetCheckpoint(ctx, bridge.PrunePass, "", 1))
				done = k.SliceDone()
				return nil
			}
			err := h.run(bridge.PruneArgs{Connection: id})
			require.Equal(t, tc.preempt, done)
			if tc.preempt {
				require.Zero(t, snoozedFor(t, err))
				// The next slice does not start while it waits.
				require.Equal(t, 30*time.Second,
					snoozedFor(t, h.run(bridge.PruneArgs{Connection: id})))
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestIncrementalCrawlRunsInSlices(t *testing.T) {
	// Every slice ends at the connector's first check.
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Nanosecond))
	id := h.env.Conn.ID
	h.stub.onCrawl = func(ctx context.Context, k *bridge.Kit) error {
		var done int
		if _, err := k.State().Get(ctx, "done", &done); err != nil {
			return err
		}
		if err := k.State().Set(ctx, "done", done+1); err != nil {
			return err
		}
		if done+1 < 3 {
			require.True(t, k.SliceDone())
		}
		return nil
	}
	for range 2 {
		require.Zero(t, snoozedFor(t, h.run(bridge.CrawlArgs{Connection: id})),
			"a slice that ended runs again at once")
		require.Nil(t, h.conn(id).LastCrawlAt, "the crawl is stamped only at its end")
	}
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	require.NotNil(t, h.conn(id).LastCrawlAt)
	require.Equal(t, 3, h.stub.count("crawl"))
}

func TestPruneRunsInSlicesAndCarriesItsMark(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Nanosecond))
	ctx, id := t.Context(), h.env.Conn.ID
	checkpoint := func(k *bridge.Kit) (int, bool) {
		var n int
		ok, err := k.State().Checkpoint(ctx, bridge.PrunePass, "", &n)
		require.NoError(t, err)
		return n, ok
	}

	// The first slice marks the prune partial and ends; the second sees the
	// mark and fails; the third resumes, still partial, and finishes.
	h.stub.onPrune = func(ctx context.Context, k *bridge.Kit) error {
		require.False(t, k.Partial())
		k.MarkPartial()
		require.NoError(t, k.State().SetCheckpoint(ctx, bridge.PrunePass, "", 1))
		require.True(t, k.SliceDone())
		return nil
	}
	require.Zero(t, snoozedFor(t, h.run(bridge.PruneArgs{Connection: id})))
	require.Nil(t, h.conn(id).LastPruneAt, "the prune is stamped only at its end")

	boom := errors.New("boom")
	h.stub.onPrune = func(ctx context.Context, k *bridge.Kit) error {
		require.True(t, k.Partial(), "an earlier slice's mark holds for the prune")
		n, ok := checkpoint(k)
		require.True(t, ok)
		require.Equal(t, 1, n)
		return boom
	}
	require.ErrorIs(t, h.run(bridge.PruneArgs{Connection: id}), boom)

	h.stub.onPrune = func(_ context.Context, k *bridge.Kit) error {
		require.True(t, k.Partial(), "a slice that failed kept the mark")
		return nil
	}
	require.NoError(t, h.run(bridge.PruneArgs{Connection: id}))
	require.NotNil(t, h.conn(id).LastPruneAt)
	_, ok := checkpoint(h.env.Kit())
	require.False(t, ok, "the prune's end clears its checkpoints")

	h.stub.onPrune = func(_ context.Context, k *bridge.Kit) error {
		require.False(t, k.Partial(), "the next prune counts afresh")
		return nil
	}
	require.NoError(t, h.run(bridge.PruneArgs{Connection: id}))
	require.Equal(t, 4, h.stub.count("prune"))
}
