package bridge_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
)

func coverageOf(t *testing.T, h *harness) map[string]bridge.Unreachable {
	t.Helper()
	rows, err := h.host.Coverage(t.Context(), h.env.Conn.ID)
	require.NoError(t, err)
	out := map[string]bridge.Unreachable{}
	for _, r := range rows {
		out[r.Kind+"/"+r.Name] = r
	}
	return out
}

func report(entries ...[3]string) func(context.Context, *bridge.Kit) error {
	return func(_ context.Context, k *bridge.Kit) error {
		for _, e := range entries {
			k.Unreachable(e[0], e[1], e[2])
		}
		return nil
	}
}

func TestUnreachableRecordedOnCompletedRun(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	h.stub.onAccess = report([3]string{"channel", "C1", "bot not invited"})
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	got := coverageOf(t, h)
	require.Len(t, got, 1)
	row := got["channel/C1"]
	require.Equal(t, "bot not invited", row.Reason)
	require.False(t, row.FirstSeen.IsZero())
	require.False(t, row.LastSeen.Before(row.FirstSeen))
}

func TestUnreachableClearedWhenReachable(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	h.stub.onAccess = report([3]string{"channel", "C1", "r"}, [3]string{"channel", "C2", "r"})
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.Len(t, coverageOf(t, h), 2)
	first := coverageOf(t, h)["channel/C1"].FirstSeen

	h.stub.onAccess = report([3]string{"channel", "C1", "still"})
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	got := coverageOf(t, h)
	require.Len(t, got, 1, "C2 became reachable")
	require.Equal(t, "still", got["channel/C1"].Reason)
	require.True(t, got["channel/C1"].FirstSeen.Equal(first), "first seen survives")
}

func TestPartialRunKeepsCoverage(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	h.stub.onAccess = report([3]string{"channel", "C1", "r"})
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))

	h.stub.onAccess = func(_ context.Context, k *bridge.Kit) error {
		k.MarkPartial()
		k.Unreachable("channel", "C2", "r")
		return nil
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	got := coverageOf(t, h)
	require.Contains(t, got, "channel/C1", "a partial run never clears")
	require.Contains(t, got, "channel/C2", "but it upserts")

	// A run that errors out keeps them too.
	h.stub.onAccess = func(_ context.Context, k *bridge.Kit) error {
		return context.DeadlineExceeded
	}
	require.Error(t, h.run(bridge.AccessArgs{Connection: id}))
	require.Len(t, coverageOf(t, h), 2)
}

func TestUnreachableRejectsBadKind(t *testing.T) {
	h := newHarness(t, newAllStub)
	h.stub.onAccess = func(_ context.Context, k *bridge.Kit) error {
		for _, kind := range []string{"", "Channel", "has space", "x_y", strings.Repeat("a", 33), "ok-kind"} {
			k.Unreachable(kind, "n", "r")
		}
		return nil
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: h.env.Conn.ID}))
	got := coverageOf(t, h)
	require.Len(t, got, 1)
	require.Contains(t, got, "ok-kind/n")
}

func TestUnreachableBoundsAndScrubs(t *testing.T) {
	h := newHarness(t, newAllStub)
	h.stub.onAccess = func(_ context.Context, k *bridge.Kit) error {
		k.Unreachable("channel", strings.Repeat("n", 300), strings.Repeat("é", 1000))
		k.Unreachable("channel", "url",
			"GET https://user:pw@api.example.com/v1/x?token=abc&y=1 failed; see https://a.b/c#frag")
		return nil
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: h.env.Conn.ID}))
	for _, r := range coverageOf(t, h) {
		require.LessOrEqual(t, len(r.Name), 256)
		require.LessOrEqual(t, len(r.Reason), 1024)
		require.True(t, utf8Valid(r.Reason))
		require.NotContains(t, r.Reason, "token=")
		require.NotContains(t, r.Reason, "pw@")
		require.NotContains(t, r.Reason, "frag")
	}
	require.Equal(t, "GET https://api.example.com/v1/x failed; see https://a.b/c",
		coverageOf(t, h)["channel/url"].Reason)
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "") == s }

func TestUnreachableRowsPerConnectionAreCapped(t *testing.T) {
	h := newHarness(t, newAllStub)
	h.stub.onAccess = func(_ context.Context, k *bridge.Kit) error {
		for i := range bridge.MaxCoverageRows + 20 {
			k.Unreachable("channel", "c"+strings.Repeat("0", 3)+string(rune('a'+i%26))+
				strings.Repeat("x", i/26), "r")
		}
		return nil
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: h.env.Conn.ID}))
	require.Len(t, coverageOf(t, h), bridge.MaxCoverageRows)
}

func TestTeardownRemovesCoverage(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, id := t.Context(), h.env.Conn.ID
	h.stub.onAccess = report([3]string{"channel", "C1", "r"})
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.NoError(t, h.host.RemoveConnection(ctx, id))
	require.NoError(t, h.run(bridge.TeardownArgs{Connection: id}))
	var n int64
	require.NoError(t, h.env.DB.Model(&bridge.CoverageRow{}).
		Where("connection = ?", id).Count(&n).Error)
	require.Zero(t, n)
	_, err := h.host.Coverage(ctx, id)
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
}

func TestCoverageIsNotReadableOfRemovedConnection(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, id := t.Context(), h.env.Conn.ID
	require.NoError(t, h.host.RemoveConnection(ctx, id))
	_, err := h.host.Coverage(ctx, id)
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
}

// A full crawl runs over many job slices: what a slice reports survives to
// the end, and the end clears only what no slice of the attempt reported.
func TestUnreachableSurvivesFullCrawlSlices(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Nanosecond))
	ctx, id := t.Context(), h.env.Conn.ID

	// A leftover from an earlier crawl, and one an access sync reported.
	h.stub.onAccess = report([3]string{"channel", "acc", "r"})
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.NoError(t, h.env.DB.Create(&bridge.CoverageRow{
		Connection: id, Kind: "channel", Name: "old", Reason: "r", Pass: "full",
		RunID: "gen:0", FirstSeen: time.Now(), LastSeen: time.Now(),
	}).Error)

	// One entry per slice, three slices; the first two end at SliceDone.
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		var done int
		if _, err := k.State().Get(ctx, "done", &done); err != nil {
			return err
		}
		if done == 3 {
			return nil
		}
		k.Unreachable("channel", "slice-"+string(rune('a'+done)), "r")
		if err := k.State().Set(ctx, "done", done+1); err != nil {
			return err
		}
		if done+1 < 3 && k.SliceDone() {
			return nil
		}
		return nil
	}
	require.Zero(t, snoozedFor(t, h.run(bridge.FullArgs{Connection: id})))
	require.Contains(t, coverageOf(t, h), "channel/slice-a", "written as reported")
	require.Contains(t, coverageOf(t, h), "channel/old", "no clear before the end")
	require.Zero(t, snoozedFor(t, h.run(bridge.FullArgs{Connection: id})))
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))

	got := coverageOf(t, h)
	require.Contains(t, got, "channel/slice-a", "an earlier slice's entry is not cleared")
	require.Contains(t, got, "channel/slice-b")
	require.Contains(t, got, "channel/slice-c")
	require.NotContains(t, got, "channel/old", "a complete crawl clears what it did not report")
	require.Contains(t, got, "channel/acc", "the crawl does not clear the access sync's")
	require.NotNil(t, h.conn(id).LastFullAt)
	_ = ctx
}

func TestPartialFullCrawlKeepsCoverage(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	h.stub.onFull = report([3]string{"channel", "a", "r"})
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.Contains(t, coverageOf(t, h), "channel/a")

	h.stub.onFull = func(_ context.Context, k *bridge.Kit) error {
		k.MarkPartial()
		k.Unreachable("channel", "b", "r")
		return nil
	}
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	got := coverageOf(t, h)
	require.Contains(t, got, "channel/a", "a partial attempt clears nothing")
	require.Contains(t, got, "channel/b")

	h.stub.onFull = report([3]string{"channel", "b", "r"})
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	got = coverageOf(t, h)
	require.NotContains(t, got, "channel/a")
	require.Contains(t, got, "channel/b")
}

func TestOtherPassesOnlyUpsertCoverage(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	h.stub.onCrawl = report([3]string{"channel", "x", "r"})
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	h.stub.onCrawl = report([3]string{"channel", "y", "r"})
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	got := coverageOf(t, h)
	require.Contains(t, got, "channel/x")
	require.Contains(t, got, "channel/y")
}
