package spaces_test

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func newOplogSpace(t *testing.T) (*spaces.Store, habitat_syntax.SpaceURI) {
	t.Helper()
	s := spaces_testutil.NewTestStore(t)
	space, err := s.CreateSpace(
		t.Context(), orgID, groupType, "oplog", spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	return s, space
}

func putWrite(t *testing.T, rkey syntax.RecordKey, text string) spaces.Write {
	t.Helper()
	return spaces.Write{
		Action: spaces.WritePut, Collection: noteCollection, Rkey: rkey,
		Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"text": text}),
	}
}

// TestOplogKeepsEveryOp is S3: a record written twice between two syncs has
// both ops in the log, each naming the version before it, so a syncer folds
// its set hash through them without refetching the repo.
func TestOplogKeepsEveryOp(t *testing.T) {
	s, space := newOplogSpace(t)
	ctx := t.Context()
	putNote(t, s, space, alice, noteCollection, "a", "one")
	putNote(t, s, space, alice, noteCollection, "a", "two")
	require.NoError(t, s.DeleteRecord(ctx, space, alice, noteCollection, "a"))

	page, err := s.ListRepoOps(ctx, space, alice, "", 10)
	require.NoError(t, err)
	require.Len(t, page.Ops, 3)
	create, update, del := page.Ops[0], page.Ops[1], page.Ops[2]

	require.True(t, create.Cid.Defined())
	require.False(t, create.Prev.Defined(), "a create has no previous version")
	require.Equal(t, create.Cid, update.Prev)
	require.True(t, update.Cid.Defined())
	require.Equal(t, update.Cid, del.Prev)
	require.False(t, del.Cid.Defined(), "a delete leaves no version")
	require.Less(t, create.Rev, update.Rev)
	require.Less(t, update.Rev, del.Rev)
	for _, op := range page.Ops {
		require.Nil(t, op.Value, "the record has changed since, or is gone")
	}
}

func TestOplogCarriesTheCurrentValue(t *testing.T) {
	s, space := newOplogSpace(t)
	ctx := t.Context()
	putNote(t, s, space, alice, noteCollection, "a", "one")
	putNote(t, s, space, alice, noteCollection, "a", "two")

	page, err := s.ListRepoOps(ctx, space, alice, "", 10)
	require.NoError(t, err)
	require.Len(t, page.Ops, 2)
	require.Nil(t, page.Ops[0].Value, "superseded by the second write")
	require.Equal(t, map[string]any{"text": "two"}, page.Ops[1].Value)
}

// TestOplogOneRevPerBatch is S4: the ops of one ApplyWrites share a rev,
// which is the repo's head, and are told apart by their index.
func TestOplogOneRevPerBatch(t *testing.T) {
	s, space := newOplogSpace(t)
	ctx := t.Context()
	_, err := s.ApplyWrites(ctx, space, alice, []spaces.Write{
		putWrite(t, "a", "one"), putWrite(t, "b", "two"), putWrite(t, "c", "three"),
	})
	require.NoError(t, err)

	page, err := s.ListRepoOps(ctx, space, alice, "", 10)
	require.NoError(t, err)
	require.Len(t, page.Ops, 3)
	head, _, found, err := s.RepoHead(ctx, space, alice)
	require.NoError(t, err)
	require.True(t, found)
	for i, op := range page.Ops {
		require.Equal(t, head, op.Rev.String())
		require.Equal(t, i, op.Idx)
	}
	require.Equal(t, spaces.OpsAfter(syntax.TID(head)), page.Next)

	// A write that changes nothing takes no index.
	_, err = s.ApplyWrites(ctx, space, alice, []spaces.Write{
		putWrite(t, "a", "one"), putWrite(t, "b", "changed"),
	})
	require.NoError(t, err)
	page, err = s.ListRepoOps(ctx, space, alice, page.Next, 10)
	require.NoError(t, err)
	require.Len(t, page.Ops, 1)
	require.Equal(t, syntax.RecordKey("b"), page.Ops[0].Rkey)
	require.Equal(t, 0, page.Ops[0].Idx)
}

// TestOplogPagesThroughABatch is S5: a page can end inside a batch, and its
// cursor resumes at the next op of that batch rather than at the next rev.
func TestOplogPagesThroughABatch(t *testing.T) {
	s, space := newOplogSpace(t)
	ctx := t.Context()
	putNote(t, s, space, alice, noteCollection, "first", "zero")
	_, err := s.ApplyWrites(ctx, space, alice, []spaces.Write{
		putWrite(t, "a", "one"), putWrite(t, "b", "two"), putWrite(t, "c", "three"),
	})
	require.NoError(t, err)
	head, _, _, err := s.RepoHead(ctx, space, alice)
	require.NoError(t, err)

	var rkeys []syntax.RecordKey
	var cursor spaces.OpCursor
	for {
		page, err := s.ListRepoOps(ctx, space, alice, cursor, 2)
		require.NoError(t, err)
		require.NotNil(t, page.Commit)
		for _, op := range page.Ops {
			rkeys = append(rkeys, op.Rkey)
		}
		if page.Next != "" {
			cursor = page.Next
		}
		// Inside the batch the cursor doesn't cover the head yet.
		if len(rkeys) == 2 {
			require.False(t, cursor.Covers(syntax.TID(head)))
		}
		if len(page.Ops) < 2 {
			break
		}
	}
	require.Equal(t, []syntax.RecordKey{"first", "a", "b", "c"}, rkeys)
	require.True(t, cursor.Covers(syntax.TID(head)))
}

func TestOplogCursorRoundTrips(t *testing.T) {
	rev := syntax.NewTIDNow(0)
	for _, raw := range []string{rev.String(), rev.String() + "/3"} {
		cursor, err := spaces.ParseOpCursor(raw)
		require.NoError(t, err)
		require.Equal(t, raw, string(cursor))
	}
	for _, raw := range []string{"nope", rev.String() + "/", rev.String() + "/-1", "/3"} {
		_, err := spaces.ParseOpCursor(raw)
		require.ErrorIs(t, err, spaces.ErrInvalidCursor, raw)
	}
	empty, err := spaces.ParseOpCursor("")
	require.NoError(t, err)
	require.Empty(t, empty)
}

// TestOplogGeneratedRkeysDiffer: creates without an rkey in one batch share
// its rev, so the rkey can't be the rev.
func TestOplogGeneratedRkeysDiffer(t *testing.T) {
	s, space := newOplogSpace(t)
	results, err := s.ApplyWrites(t.Context(), space, alice, []spaces.Write{
		{Action: spaces.WriteCreate, Collection: noteCollection,
			Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "one"})},
		{Action: spaces.WriteCreate, Collection: noteCollection,
			Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "two"})},
	})
	require.NoError(t, err)
	require.Len(t, results, 2)
	require.NotEqual(t, results[0].URI, results[1].URI)
}

// TestOplogGoesWithItsSpace: a deleted space's ops are dropped, so a space
// recreated at the same URI starts a new log.
func TestOplogGoesWithItsSpace(t *testing.T) {
	s, space := newOplogSpace(t)
	ctx := t.Context()
	putNote(t, s, space, alice, noteCollection, "a", "one")
	require.NoError(t, s.DeleteSpace(ctx, space))
	heads, err := s.ListRepoHeads(ctx)
	require.NoError(t, err)
	require.Empty(t, heads)

	_, err = s.CreateSpace(
		ctx, orgID, groupType, "oplog", spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	page, err := s.ListRepoOps(ctx, space, alice, "", 10)
	require.NoError(t, err)
	require.Empty(t, page.Ops)
}

// listRepoOps is ListRepoOps with its page spread out, for tests that only
// look at the ops or the commit.
func listRepoOps(
	ctx context.Context,
	s *spaces.Store,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	after spaces.OpCursor,
	limit int,
) ([]spaces.Op, *spacecommit.Commit, error) {
	page, err := s.ListRepoOps(ctx, space, repo, after, limit)
	return page.Ops, page.Commit, err
}

// cidString is c, or "" when it is undefined.
func cidString(c cid.Cid) string {
	if !c.Defined() {
		return ""
	}
	return c.String()
}

// follower folds a repo's oplog the way a syncer that verifies it does
// (external/jetstream-spaces, stageOps): from the head it last verified, it
// pages the log, checks each op against its own index, and checks the last
// page's commit against the set hash it folded.
type follower struct {
	index map[string]cid.Cid
	hash  spacecommit.LtHash
	rev   syntax.TID
}

// follow reads the log after the follower's head, pageSize ops at a time.
func (f *follower) follow(
	t *testing.T, s *spaces.Store, space habitat_syntax.SpaceURI, pageSize int,
) {
	t.Helper()
	if f.index == nil {
		f.index = map[string]cid.Cid{}
	}
	cursor := spaces.OpsAfter(f.rev)
	last := f.rev
	seen := map[spaces.OpCursor]bool{}
	for {
		page, err := s.ListRepoOps(t.Context(), space, alice, cursor, pageSize)
		require.NoError(t, err)
		for _, op := range page.Ops {
			require.Greater(t, op.Rev, f.rev, "an op at or before the verified head")
			require.GreaterOrEqual(t, op.Rev, last, "ops out of revision order")
			last = op.Rev
			path := op.Collection.String() + "/" + op.Rkey.String()
			current, exists := f.index[path]
			if op.Prev.Defined() {
				require.True(t, exists, "%s: replaces a record the index lacks", path)
				require.Equal(t, current, op.Prev, "%s: prev is not the indexed version", path)
			} else {
				require.False(t, exists, "%s: a create of a record the index holds", path)
			}
			if exists {
				f.hash.Remove(spacecommit.RecordElement(op.Collection, op.Rkey, current.String()))
			}
			if op.Deletes() {
				delete(f.index, path)
				continue
			}
			f.hash.Add(spacecommit.RecordElement(op.Collection, op.Rkey, op.Cid.String()))
			f.index[path] = op.Cid
		}
		if len(page.Ops) < pageSize {
			require.NotNil(t, page.Commit)
			require.GreaterOrEqual(t, page.Commit.Rev, last.String())
			require.True(t, page.Commit.Matches(&f.hash), "the folded hash is not the head's")
			f.rev = syntax.TID(page.Commit.Rev)
			return
		}
		require.False(t, seen[page.Next], "a repeated cursor")
		seen[page.Next] = true
		cursor = page.Next
	}
}

// A syncer that verifies the oplog op by op stays in step through updates,
// deletes, a record written again after its delete, batches and writes that
// change nothing, whatever its page size.
func TestOplogVerifiesForAFollower(t *testing.T) {
	for _, pageSize := range []int{1, 2, 3, 100} {
		s, space := newOplogSpace(t)
		ctx := t.Context()
		var f follower
		step := func(writes ...spaces.Write) {
			t.Helper()
			_, err := s.ApplyWrites(ctx, space, alice, writes)
			require.NoError(t, err)
		}
		del := func(rkey syntax.RecordKey) spaces.Write {
			return spaces.Write{Action: spaces.WriteDelete, Collection: noteCollection, Rkey: rkey}
		}

		step(putWrite(t, "a", "one"), putWrite(t, "b", "one"), putWrite(t, "c", "one"))
		f.follow(t, s, space, pageSize)
		require.Len(t, f.index, 3)

		// Written twice and deleted between two syncs.
		step(putWrite(t, "a", "two"))
		step(putWrite(t, "a", "three"), del("b"))
		// Deleted and written again, in one batch and across two.
		step(del("c"), putWrite(t, "c", "two"))
		step(del("a"))
		step(putWrite(t, "a", "four"), putWrite(t, "d", "one"))
		// Nothing changes.
		step(putWrite(t, "d", "one"))
		f.follow(t, s, space, pageSize)
		require.Len(t, f.index, 3, "a, c and d")

		// Nothing new.
		f.follow(t, s, space, pageSize)
	}
}
