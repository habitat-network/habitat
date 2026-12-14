package spaces_test

import (
	"fmt"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// TestOplogPostgresPagesThroughABatch runs the oplog's paging and its join
// to the records' current values on Postgres, whose row-value comparisons
// and locking the SQLite tests don't exercise.
func TestOplogPostgresPagesThroughABatch(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Postgres")
	}
	d := keyvaltest.NewDB(t)
	require.NoError(t, db.Migrate(t.Context(), d, nil, spaces.Models()))
	s := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(d), spaces_testutil.WithNotifier(spaces.Notifiers{}))
	ctx := t.Context()
	space, err := s.CreateSpace(
		ctx, orgID, groupType, "oplog", spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)

	putNote(t, s, space, alice, noteCollection, "a", "replaced")
	_, err = s.ApplyWrites(ctx, space, alice, []spaces.Write{
		putWrite(t, "a", "one"), putWrite(t, "b", "two"), putWrite(t, "c", "three"),
		{Action: spaces.WriteDelete, Collection: noteCollection, Rkey: "c"},
	})
	require.NoError(t, err)

	var got []string
	var cursor spaces.OpCursor
	for {
		page, err := s.ListRepoOps(ctx, space, alice, cursor, 2)
		require.NoError(t, err)
		for _, op := range page.Ops {
			text := ""
			if op.Value != nil {
				text = fmt.Sprint(op.Value["text"])
			}
			got = append(got, string(op.Rkey)+"="+text)
		}
		if page.Next != "" {
			cursor = page.Next
		}
		if len(page.Ops) < 2 {
			break
		}
	}
	// a's first version and c's only one were replaced within the log.
	require.Equal(t, []string{"a=", "a=one", "b=two", "c=", "c="}, got)
	head, _, _, err := s.RepoHead(ctx, space, alice)
	require.NoError(t, err)
	require.True(t, cursor.Covers(syntax.TID(head)))
}
