package search

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/jobs"

	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// searchJobs returns the args of every search job inserted so far, by kind,
// in insertion order.
func searchJobs(t *testing.T, q *jobs.Queue) map[string][]map[string]any {
	t.Helper()
	res, err := q.Client().JobList(t.Context(), river.NewJobListParams().
		Kinds("search_index_repo", "search_refresh_access", "search_purge_space").
		States(rivertype.JobStates()...).First(100))
	require.NoError(t, err)
	out := map[string][]map[string]any{}
	for _, j := range res.Jobs {
		var args map[string]any
		require.NoError(t, json.Unmarshal(j.EncodedArgs, &args))
		out[j.Kind] = append(out[j.Kind], args)
	}
	return out
}

func TestQueueListensAndInsertsJobs(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := habitat_syntax.ConstructSpaceURI(testOrg, testType, "a")
	elsewhere := habitat_syntax.ConstructSpaceURI("did:plc:remote", testType, "b")
	const rev, remoteRev = syntax.TID("3jzfcijpj2z2a"), syntax.TID("3jzfcijpj2z2b")
	require.NoError(t, it.db.Transaction(func(tx *gorm.DB) error {
		require.NoError(t, it.events.RecordsWritten.Emit(ctx, tx, spaceevents.RecordsWritten{
			Space: space, Repo: testRepo, Rev: rev,
		}))
		// A space hosted elsewhere is indexed too: the job is the only path.
		require.NoError(t, it.events.RecordsWritten.Emit(ctx, tx, spaceevents.RecordsWritten{
			Space: elsewhere, Repo: testRepo, Rev: rev, AuthorityElsewhere: true,
		}))
		require.NoError(t, it.events.RemoteRecordsSynced.Emit(ctx, tx,
			spaceevents.RemoteRecordsSynced{Space: space, Repo: "did:plc:bob", Rev: remoteRev}))
		require.NoError(t, it.events.SpaceDeleted.Emit(ctx, tx,
			spaceevents.SpaceDeleted{Space: elsewhere}))
		return it.events.AccessChanged.Emit(ctx, tx, spaceevents.AccessChanged{Space: space})
	}))
	it.drain()
	// Dispatch jobs run concurrently, so the order of their inserts isn't
	// fixed.
	got := searchJobs(t, it.queue)
	require.ElementsMatch(t, []map[string]any{
		{"space": string(space), "repo": string(testRepo), "rev": string(rev)},
		{"space": string(elsewhere), "repo": string(testRepo), "rev": string(rev)},
		{"space": string(space), "repo": "did:plc:bob", "rev": string(remoteRev)},
	}, got["search_index_repo"])
	require.Equal(t, []map[string]any{{"space": string(elsewhere)}}, got["search_purge_space"])
	require.Equal(t, []map[string]any{{"space": string(space)}}, got["search_refresh_access"])
	require.Len(t, got, 3)
}

func TestQueueNothingQueuedForARolledBackChange(t *testing.T) {
	it := setupIndexer(t)
	ctx := t.Context()
	space := habitat_syntax.ConstructSpaceURI(testOrg, testType, "a")
	errRollback := errors.New("roll back")
	err := it.db.Transaction(func(tx *gorm.DB) error {
		require.NoError(t, it.events.AccessChanged.Emit(ctx, tx,
			spaceevents.AccessChanged{Space: space}))
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	it.drain()
	require.Empty(t, searchJobs(t, it.queue))
}
