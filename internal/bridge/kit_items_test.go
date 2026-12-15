package bridge_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func staleIDs(t *testing.T, k *bridge.Kit, gen int64) []string {
	t.Helper()
	var ids []string
	for it, err := range k.Items().Stale(t.Context(), gen) {
		require.NoError(t, err)
		ids = append(ids, it.ExternalID)
	}
	return ids
}

func TestItemsStale(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	for _, id := range []string{"a", "b", "c"} {
		_, err := k.Records(space).PutDocument(t.Context(), id, doc(id, ""), bridge.Origin{})
		require.NoError(t, err)
	}

	gen, resumed, err := k.Items().BeginGeneration(t.Context())
	require.NoError(t, err)
	require.False(t, resumed)
	require.NoError(t, k.Items().Touch(t.Context(), "a", gen))
	require.NoError(t, k.Items().Touch(t.Context(), "c", gen))
	require.Equal(t, []string{"b"}, staleIDs(t, k, gen))

	// A put during the generation counts as seen.
	_, err = k.Records(space).PutDocument(t.Context(), "b", doc("b2", ""), bridge.Origin{})
	require.NoError(t, err)
	require.Empty(t, staleIDs(t, k, gen))
}

func TestItemsStalePagesAndSurvivesDeletes(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	const n = 1200
	rows := make([]bridge.Item, n)
	for i := range rows {
		id := fmt.Sprintf("item-%05d", i)
		rows[i] = bridge.Item{
			Connection: env.Conn.ID, ExternalID: id, Collection: bridge.DocumentCollection,
			Space: space, Rkey: bridge.DocumentKey(env.Conn.ID, id),
		}
	}
	require.NoError(t, env.DB.CreateInBatches(rows, 200).Error)
	gen, _, err := k.Items().BeginGeneration(t.Context())
	require.NoError(t, err)

	var seen []string
	for it, err := range k.Items().Stale(t.Context(), gen) {
		require.NoError(t, err)
		seen = append(seen, it.ExternalID)
		require.NoError(t, k.Records(space).Delete(t.Context(), it.ExternalID))
	}
	require.Len(t, seen, n)
	require.True(t, slices.IsSorted(seen))
}

func TestItemsGenerationResumes(t *testing.T) {
	env := bridgetest.NewEnv(t)
	first, resumed, err := env.Kit().Items().BeginGeneration(t.Context())
	require.NoError(t, err)
	require.False(t, resumed)

	// Another slice of the same crawl, in another job.
	again, resumed, err := env.Kit().Items().BeginGeneration(t.Context())
	require.NoError(t, err)
	require.True(t, resumed)
	require.Equal(t, first, again)

	require.NoError(t, env.Kit().Items().EndGeneration(t.Context()))
	next, resumed, err := env.Kit().Items().BeginGeneration(t.Context())
	require.NoError(t, err)
	require.False(t, resumed)
	require.Greater(t, next, first)

	other := env.NewConnection()
	theirs, resumed, err := env.KitFor(other, env.Fence).Items().BeginGeneration(t.Context())
	require.NoError(t, err)
	require.False(t, resumed)
	require.Equal(t, int64(1), theirs, "generations are per connection")
}

func TestStateRoundTrip(t *testing.T) {
	env := bridgetest.NewEnv(t)
	s := env.Kit().State()
	type cursor struct{ Page string }

	var got cursor
	found, err := s.Get(t.Context(), "cursor", &got)
	require.NoError(t, err)
	require.False(t, found)

	require.NoError(t, s.Set(t.Context(), "cursor", cursor{Page: "p1"}))
	require.NoError(t, s.Set(t.Context(), "cursor", cursor{Page: "p2"}))
	found, err = s.Get(t.Context(), "cursor", &got)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "p2", got.Page)

	// Another connection has its own state.
	found, err = env.KitFor(env.NewConnection(), env.Fence).State().
		Get(t.Context(), "cursor", &got)
	require.NoError(t, err)
	require.False(t, found)

	require.ErrorIs(t, s.Set(t.Context(), "cp/x/y", 1), bridge.ErrReservedStateKey)
	require.ErrorIs(t, s.Set(t.Context(), "kit/gen/open", 1), bridge.ErrReservedStateKey)
}

func TestStateCheckpoints(t *testing.T) {
	env := bridgetest.NewEnv(t)
	s := env.Kit().State()
	ctx := t.Context()
	require.NoError(t, s.SetCheckpoint(ctx, "crawl", "chan/1", "t1"))
	require.NoError(t, s.SetCheckpoint(ctx, "crawl", "chan/2", "t2"))
	require.NoError(t, s.SetCheckpoint(ctx, "crawlx", "chan/1", "other pass"))
	require.NoError(t, s.SetCheckpoint(ctx, "Crawl", "chan/1", "other case"))
	require.NoError(t, s.Set(ctx, "unrelated", "keep"))

	var v string
	found, err := s.Checkpoint(ctx, "crawl", "chan/2", &v)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "t2", v)

	require.NoError(t, s.ClearCheckpoints(ctx, "crawl"))
	found, err = s.Checkpoint(ctx, "crawl", "chan/1", &v)
	require.NoError(t, err)
	require.False(t, found)
	found, err = s.Checkpoint(ctx, "crawl", "chan/2", &v)
	require.NoError(t, err)
	require.False(t, found)
	for _, pass := range []string{"crawlx", "Crawl"} {
		found, err = s.Checkpoint(ctx, pass, "chan/1", &v)
		require.NoError(t, err)
		require.True(t, found, pass)
	}
	found, err = s.Get(ctx, "unrelated", &v)
	require.NoError(t, err)
	require.True(t, found)

	require.ErrorIs(t, s.ClearCheckpoints(ctx, "a/b"), bridge.ErrInvalidPass)
}

func TestFailureIsRecordedAndRetried(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())

	k.Fail(bridge.Failure{ExternalID: "x", Reason: "boom"})
	require.Equal(t, []bridge.Failure{{ExternalID: "x", Reason: "boom"}}, k.Failures())
	var row bridge.FailureRow
	require.NoError(t, env.DB.Where("external_id = ?", "x").Take(&row).Error)
	require.False(t, row.LastTriedAt.IsZero())

	retries, err := env.Kit().Retries(t.Context())
	require.NoError(t, err)
	require.Equal(t, []bridge.Failure{{ExternalID: "x", Reason: "boom"}}, retries)

	_, err = env.Kit().Records(space).PutDocument(t.Context(), "x", doc("X", ""), bridge.Origin{})
	require.NoError(t, err)
	retries, err = env.Kit().Retries(t.Context())
	require.NoError(t, err)
	require.Empty(t, retries)

	for range 5 {
		k.Fail(bridge.Failure{ExternalID: "y", Reason: "again"})
	}
	require.Len(t, k.Failures(), 2, "one entry per item in a run")
	retries, err = env.Kit().Retries(t.Context())
	require.NoError(t, err)
	require.Empty(t, retries, "five attempts and out")

	require.NoError(t, env.DB.Model(&bridge.FailureRow{}).Where("external_id = ?", "y").
		Update("last_tried_at", time.Now().Add(-25*time.Hour)).Error)
	retries, err = env.Kit().Retries(t.Context())
	require.NoError(t, err)
	require.Equal(t, []bridge.Failure{{ExternalID: "y", Reason: "again"}}, retries)

	require.NoError(t, k.Resolved(t.Context(), "y"))
	retries, err = env.Kit().Retries(t.Context())
	require.NoError(t, err)
	require.Empty(t, retries)
}

// TestFailKeepsItemInOpenGeneration pins that a failed item counts as seen
// in the open generation, so the sweep keeps its old records, without the
// connector touching it; with no generation open, Fail leaves the item map
// alone.
func TestFailKeepsItemInOpenGeneration(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx, k := t.Context(), env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	for _, id := range []string{"bad", "gone"} {
		_, err := k.Records(space).PutDocument(ctx, id, doc(id, ""), bridge.Origin{})
		require.NoError(t, err)
	}
	generationOf := func(id string) int64 {
		items, err := k.Items().Get(ctx, id)
		require.NoError(t, err)
		require.Len(t, items, 1)
		return items[0].Generation
	}
	before := generationOf("bad")

	k.Fail(bridge.Failure{ExternalID: "bad", Reason: "unreadable"})
	require.Equal(t, before, generationOf("bad"), "no generation open: nothing to keep it in")

	gen, _, err := k.Items().BeginGeneration(ctx)
	require.NoError(t, err)
	k.Fail(bridge.Failure{ExternalID: "bad", Reason: "unreadable"})
	require.Equal(t, gen, generationOf("bad"))
	require.Equal(t, []string{"gone"}, staleIDs(t, k, gen), "the failed item is not swept")
	require.False(t, k.Partial(), "a failure is not a touch: one of none is not partial")
}

func TestPartialOnFailureFraction(t *testing.T) {
	tests := []struct {
		name              string
		touches, failures int
		want              bool
	}{
		{"over a tenth", 100, 11, true},
		{"exactly a tenth", 100, 10, false},
		{"too few touches to judge", 19, 19, false},
		{"twenty touches", 20, 3, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := bridgetest.NewEnv(t)
			k := env.Kit()
			for i := range tc.touches {
				require.NoError(t, k.Items().Touch(t.Context(), fmt.Sprint("t", i), 1))
			}
			for i := range tc.failures {
				k.Fail(bridge.Failure{ExternalID: fmt.Sprint("f", i), Reason: "r"})
			}
			require.Equal(t, tc.want, k.Partial())
		})
	}
}

func TestPartialAndSliceDeadlines(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	require.False(t, k.Partial())
	require.False(t, k.SliceDone(), "unset until the worker sets it")

	require.False(t, k.WithSliceDeadline(time.Now().Add(time.Hour)).SliceDone())
	sliced := k.WithSliceDeadline(time.Now().Add(-time.Second))
	require.True(t, sliced.SliceDone())
	require.False(t, sliced.Partial(), "an ended slice is not a partial run")
	require.False(t, k.SliceDone())

	late := bridge.NewKit(
		env.Deps,
		env.Conn,
		env.SpaceTypes,
		env.Fence,
		time.Now().Add(-time.Second),
	)
	require.True(t, late.Partial())
}

func TestFencedStateAndFailureChangeNothing(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	before := env.Snapshot()
	env.CloseFence()
	require.ErrorIs(t, k.State().Set(t.Context(), "a", 1), bridge.ErrFenced)
	require.ErrorIs(t, k.State().SetCheckpoint(t.Context(), "p", "s", 1), bridge.ErrFenced)
	require.ErrorIs(t, k.State().ClearCheckpoints(t.Context(), "p"), bridge.ErrFenced)
	_, _, err := k.Items().BeginGeneration(t.Context())
	require.ErrorIs(t, err, bridge.ErrFenced)
	require.ErrorIs(t, k.Items().Touch(t.Context(), "a", 1), bridge.ErrFenced)
	k.Fail(bridge.Failure{ExternalID: "a", Reason: "r"})
	require.Equal(t, before, env.Snapshot())
}

func TestMarkPartialHoldsForTheRun(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	sliced := k.WithSliceDeadline(time.Now().Add(time.Hour))
	require.False(t, k.Partial())
	sliced.MarkPartial()
	require.True(t, k.Partial(), "copies of a kit share their run")
	require.True(t, sliced.Partial())
	require.False(t, env.Kit().Partial(), "another run is not partial")
}

func TestItemsGenerationReadsWithoutWriting(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	gen, open, err := k.Items().Generation(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(0), gen)
	require.False(t, open)

	begun, _, err := k.Items().BeginGeneration(ctx)
	require.NoError(t, err)
	// A read is not fenced, and writes nothing.
	before := env.Snapshot()
	env.CloseFence()
	gen, open, err = k.Items().Generation(ctx)
	require.NoError(t, err)
	require.Equal(t, begun, gen)
	require.True(t, open)
	require.Equal(t, before, env.Snapshot())
	env.Fence.Open()

	require.NoError(t, k.Items().EndGeneration(ctx))
	gen, open, err = k.Items().Generation(ctx)
	require.NoError(t, err)
	require.Equal(t, begun, gen, "the last generation, closed")
	require.False(t, open)
}

func TestItemsTouchScopeKeepsAScopesItems(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	s := createSpace(t, k, "s", memberPolicy())
	o := createSpace(t, k, "o", memberPolicy())
	for space, ids := range map[habitat_syntax.SpaceURI][]string{
		s: {"s1", "s2"}, o: {"o1"},
	} {
		for _, id := range ids {
			_, err := k.Records(space).PutDocument(ctx, id, doc(id, ""), bridge.Origin{})
			require.NoError(t, err)
		}
	}
	// A message beside the document: every collection of the scope is kept.
	_, err := k.Records(s).PutMessage(ctx, "s1", habitat_api.NetworkHabitatBridgeMessage{
		Text: "m", CreatedAt: "2026-12-01T10:00:00Z",
	}, bridge.Origin{})
	require.NoError(t, err)

	require.ErrorIs(t, k.Items().TouchScope(ctx, "s"), bridge.ErrNoOpenGeneration)

	gen, _, err := k.Items().BeginGeneration(ctx)
	require.NoError(t, err)
	before := env.Snapshot()
	env.CloseFence()
	require.ErrorIs(t, k.Items().TouchScope(ctx, "s"), bridge.ErrFenced)
	require.Equal(t, before, env.Snapshot())
	env.Fence.Open()

	require.NoError(t, k.Items().TouchScope(ctx, "s"))
	require.NoError(t, k.Items().TouchScope(ctx, "unknown"), "a scope with no space keeps nothing")
	require.Equal(t, []string{"o1"}, staleIDs(t, k, gen))

	// Another connection's scope of the same key is not ours to touch.
	other := env.KitFor(env.NewConnection(), env.Fence)
	theirs := createSpace(t, other, "o", memberPolicy())
	_, err = other.Records(theirs).PutDocument(ctx, "x1", doc("x1", ""), bridge.Origin{})
	require.NoError(t, err)
	otherGen, _, err := other.Items().BeginGeneration(ctx)
	require.NoError(t, err)
	require.NoError(t, k.Items().TouchScope(ctx, "o"))
	require.Empty(t, staleIDs(t, k, gen))
	require.Equal(t, []string{"x1"}, staleIDs(t, other, otherGen))
}
