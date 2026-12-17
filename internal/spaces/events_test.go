package spaces_test

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/jobs/jobstest"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	noteCollection = syntax.NSID("network.habitat.note")
	likeCollection = syntax.NSID("network.habitat.feed.like")
)

// listAll sequences and returns every event in the log matching filter.
func listAll(t *testing.T, s *spaces.Store, filter spaces.EventFilter) []spaces.Event {
	t.Helper()
	_, err := s.SequencePending(t.Context())
	require.NoError(t, err)
	events, err := s.ListEvents(t.Context(), filter, 0, 1000)
	require.NoError(t, err)
	return events
}

// commitKeys summarizes commit events as "<repo> <collection>/<rkey> <op>".
func commitKeys(t *testing.T, events []spaces.Event) []string {
	t.Helper()
	keys := make([]string, 0, len(events))
	for _, e := range events {
		switch e := e.(type) {
		case spaces.CommitEvent:
			keys = append(keys, string(e.Repo)+" "+string(e.Collection)+"/"+
				string(e.Rkey)+" "+string(e.Operation))
		case spaces.SpaceDeletedEvent:
			keys = append(keys, "deleted "+string(e.Space))
		}
	}
	return keys
}

func putNote(
	t *testing.T,
	s *spaces.Store,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	text string,
) {
	t.Helper()
	_, _, err := s.PutRecord(t.Context(), space, repo, collection, rkey,
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": text}))
	require.NoError(t, err)
}

func TestEventsLogFollowsWrites(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	ctx := t.Context()
	space, err := s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"events",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	run, err := s.SequencePending(ctx)
	head := run.Head
	require.NoError(t, err)
	require.Zero(t, head, "an empty log has head 0")

	putNote(t, s, space, alice, noteCollection, "a", "one")
	putNote(t, s, space, owner, noteCollection, "b", "two")

	// Writes are pending until sequenced.
	events, err := s.ListEvents(ctx, spaces.EventFilter{}, 0, 100)
	require.NoError(t, err)
	require.Empty(t, events)

	run, err = s.SequencePending(ctx)
	head = run.Head
	require.NoError(t, err)
	require.EqualValues(t, 2, head)
	again, err := s.SequencePending(ctx)
	require.NoError(t, err)
	require.Equal(t, head, again.Head, "sequencing with nothing pending leaves the head")

	events, err = s.ListEvents(ctx, spaces.EventFilter{}, 0, 100)
	require.NoError(t, err)
	require.Len(t, events, 2)
	first, ok := events[0].(spaces.CommitEvent)
	require.True(t, ok)
	require.Equal(t, space, first.Space)
	require.Equal(t, alice, first.Repo)
	require.Equal(t, noteCollection, first.Collection)
	require.Equal(t, syntax.RecordKey("a"), first.Rkey)
	require.Equal(t, spaces.WriteCreate, first.Operation)
	require.Equal(t, "one", first.Value["text"])
	require.True(t, first.Cid.Defined())
	require.NotEmpty(t, first.Rev)
	require.False(t, first.Time.IsZero())
	require.Less(t, first.Seq, events[1].EventSeq())

	// An update moves the record to the end of the log, and a delete does the
	// same: each record appears once, at its latest write.
	putNote(t, s, space, alice, noteCollection, "a", "one, edited")
	require.NoError(t, s.DeleteRecord(ctx, space, owner, noteCollection, "b"))
	events = listAll(t, s, spaces.EventFilter{})
	require.Equal(t, []string{
		"did:plc:alice network.habitat.note/a update",
		"did:plc:owner network.habitat.note/b delete",
	}, commitKeys(t, events))
	updated, ok := events[0].(spaces.CommitEvent)
	require.True(t, ok)
	require.Equal(t, "one, edited", updated.Value["text"])
	deleted, ok := events[1].(spaces.CommitEvent)
	require.True(t, ok)
	require.Nil(t, deleted.Value)
	require.False(t, deleted.Cid.Defined())
	require.Greater(t, updated.Seq, head, "a rewritten record takes a new seq")
}

func TestEventsApplyWritesInOrder(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	ctx := t.Context()
	space, err := s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"batch",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	value := spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "x"})
	_, err = s.ApplyWrites(ctx, space, alice, []spaces.Write{
		{Action: spaces.WriteCreate, Collection: noteCollection, Rkey: "1", Value: value},
		{Action: spaces.WriteCreate, Collection: noteCollection, Rkey: "2", Value: value},
		{Action: spaces.WriteCreate, Collection: noteCollection, Rkey: "3", Value: value},
	})
	require.NoError(t, err)
	_, err = s.ApplyWrites(ctx, space, alice, []spaces.Write{
		{Action: spaces.WriteDelete, Collection: noteCollection, Rkey: "1"},
	})
	require.NoError(t, err)

	require.Equal(t, []string{
		"did:plc:alice network.habitat.note/2 create",
		"did:plc:alice network.habitat.note/3 create",
		"did:plc:alice network.habitat.note/1 delete",
	}, commitKeys(t, listAll(t, s, spaces.EventFilter{})))
}

func TestEventsSpaceDeleted(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	ctx := t.Context()
	space, err := s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"doomed",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	putNote(t, s, space, alice, noteCollection, "a", "one")
	_, err = s.SequencePending(ctx)
	require.NoError(t, err)

	run, err := s.SequencePending(ctx)
	head := run.Head
	require.NoError(t, err)

	// The deletion supersedes the events of the space's records.
	require.NoError(t, s.DeleteSpace(ctx, space))
	events := listAll(t, s, spaces.EventFilter{})
	require.Len(t, events, 1)
	deleted, ok := events[0].(spaces.SpaceDeletedEvent)
	require.True(t, ok)
	require.Equal(t, space, deleted.Space)
	require.Greater(t, deleted.Seq, head)
	require.False(t, deleted.Time.IsZero())

	// Recreating the space retires its deletion: the new space isn't deleted.
	_, err = s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"doomed",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.Empty(t, listAll(t, s, spaces.EventFilter{}))
}

func TestEventsCursorAndLimit(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	ctx := t.Context()
	space, err := s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"paged",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	for _, rkey := range []syntax.RecordKey{"1", "2", "3", "4", "5"} {
		putNote(t, s, space, alice, noteCollection, rkey, "x")
	}
	all := listAll(t, s, spaces.EventFilter{})
	require.Len(t, all, 5)

	page, err := s.ListEvents(ctx, spaces.EventFilter{}, all[1].EventSeq(), 2)
	require.NoError(t, err)
	require.Equal(t, all[1:3], page, "the cursor is inclusive")

	page, err = s.ListEvents(ctx, spaces.EventFilter{}, all[4].EventSeq()+1, 2)
	require.NoError(t, err)
	require.Empty(t, page)
}

func TestEventsFilter(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	ctx := t.Context()
	spaceA, err := s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"a",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	spaceB, err := s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"b",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	putNote(t, s, spaceA, alice, noteCollection, "1", "x")
	putNote(t, s, spaceA, owner, likeCollection, "2", "x")
	putNote(t, s, spaceB, alice, likeCollection, "3", "x")
	require.NoError(t, s.DeleteSpace(ctx, spaceB))

	tests := []struct {
		name   string
		filter spaces.EventFilter
		want   []string
	}{
		{
			name: "match all",
			want: []string{
				"did:plc:alice network.habitat.note/1 create",
				"did:plc:owner network.habitat.feed.like/2 create",
				// spaceB's deletion supersedes its record's event.
				"deleted " + string(spaceB),
			},
		},
		{
			name:   "space",
			filter: spaces.EventFilter{Spaces: []habitat_syntax.SpaceURI{spaceA}},
			want: []string{
				"did:plc:alice network.habitat.note/1 create",
				"did:plc:owner network.habitat.feed.like/2 create",
			},
		},
		{
			name:   "repo leaves space deletions",
			filter: spaces.EventFilter{Repos: []syntax.DID{owner}},
			want: []string{
				"did:plc:owner network.habitat.feed.like/2 create",
				"deleted " + string(spaceB),
			},
		},
		{
			name: "collection",
			filter: spaces.EventFilter{
				Spaces:      []habitat_syntax.SpaceURI{spaceA},
				Collections: []syntax.NSID{noteCollection},
			},
			want: []string{"did:plc:alice network.habitat.note/1 create"},
		},
		{
			name: "collection prefix",
			filter: spaces.EventFilter{
				Spaces:             []habitat_syntax.SpaceURI{spaceA, spaceB},
				CollectionPrefixes: []string{"network.habitat.feed."},
			},
			want: []string{
				"did:plc:owner network.habitat.feed.like/2 create",
				"deleted " + string(spaceB),
			},
		},
		{
			name: "collection or prefix",
			filter: spaces.EventFilter{
				Spaces:             []habitat_syntax.SpaceURI{spaceA},
				Collections:        []syntax.NSID{noteCollection},
				CollectionPrefixes: []string{"network.habitat.feed."},
			},
			want: []string{
				"did:plc:alice network.habitat.note/1 create",
				"did:plc:owner network.habitat.feed.like/2 create",
			},
		},
		{
			name:   "prefix wildcards are literal",
			filter: spaces.EventFilter{CollectionPrefixes: []string{"network.%."}},
			want:   []string{"deleted " + string(spaceB)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, commitKeys(t, listAll(t, s, tt.filter)))
		})
	}
}

// remoteNote is a fetched op putting a note, or deleting it when text is
// empty.
func remoteNote(t *testing.T, rev syntax.TID, rkey syntax.RecordKey, text string) spaces.RemoteOp {
	t.Helper()
	op := spaces.RemoteOp{Rev: rev, Collection: noteCollection, Rkey: rkey}
	if text == "" {
		return op
	}
	record := spaces_testutil.MustMarshalRecord(t, map[string]any{"text": text})
	c, err := cid.NewPrefixV1(cid.DagCBOR, multihash.SHA2_256).Sum(record.CBOR())
	require.NoError(t, err)
	op.Value = record.CBOR()
	op.Cid = c.String()
	return op
}

func TestEventsIncludeExternalWritersRecords(t *testing.T) {
	testExternalWritersRecords(t, spaces_testutil.NewTestStore(t))
}

// testExternalWritersRecords checks that records fetched from an external
// writer's PDS are carried by s's event log.
func testExternalWritersRecords(t *testing.T, s *spaces.Store) {
	ctx := t.Context()
	space, err := s.CreateSpace(
		ctx,
		orgID,
		groupType,
		"external",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	external := syntax.DID("did:plc:external")
	clock := syntax.NewTIDClock(0)
	rev1, rev2, rev3 := clock.Next(), clock.Next(), clock.Next()

	// A local writer isn't an external one.
	putNote(t, s, space, alice, noteCollection, "a", "local")
	_, err = s.GetRemoteRepo(ctx, space, alice)
	require.ErrorIs(t, err, spaces.ErrRepoNotRemote)

	require.NoError(t, s.RegisterRemoteWrite(ctx, space, external, rev2, []byte("digest")))
	remote, err := s.GetRemoteRepo(ctx, space, external)
	require.NoError(t, err)
	require.True(t, remote.Behind())
	require.Empty(t, remote.SyncedRev)
	require.Equal(t, rev2, remote.ReportedRev)

	require.NoError(t, s.ApplyRemoteSync(ctx, space, external, spaces.RemoteSync{
		Ops: []spaces.RemoteOp{
			remoteNote(t, rev1, "x", "one"),
			remoteNote(t, rev2, "y", "two"),
		},
		Rev:     rev2,
		Rebuild: true,
	}))
	remote, err = s.GetRemoteRepo(ctx, space, external)
	require.NoError(t, err)
	require.False(t, remote.Behind())
	// Sequenced together, in the order of their revs: the external writer's
	// were minted first.
	require.Equal(t, []string{
		"did:plc:external network.habitat.note/x create",
		"did:plc:external network.habitat.note/y create",
		"did:plc:alice network.habitat.note/a create",
	}, commitKeys(t, listAll(t, s, spaces.EventFilter{})))
	events := listAll(t, s, spaces.EventFilter{Repos: []syntax.DID{external}})
	first, ok := events[0].(spaces.CommitEvent)
	require.True(t, ok)
	require.Equal(t, "one", first.Value["text"])
	require.True(t, first.Cid.Defined())
	require.Equal(t, space, first.Space)

	// Later ops replace the records they name, compacted like local ones,
	// and the collection filter applies to them.
	require.NoError(t, s.RegisterRemoteWrite(ctx, space, external, rev3, []byte("digest 2")))
	update := remoteNote(t, rev3, "x", "one, edited")
	update.Prev = first.Cid.String()
	require.NoError(t, s.ApplyRemoteSync(ctx, space, external, spaces.RemoteSync{
		Ops: []spaces.RemoteOp{update, remoteNote(t, rev3, "y", "")},
		Rev: rev3,
	}))
	require.Equal(t, []string{
		"did:plc:external network.habitat.note/x update",
		"did:plc:external network.habitat.note/y delete",
	}, commitKeys(t, listAll(t, s, spaces.EventFilter{Repos: []syntax.DID{external}})))
	require.Empty(t, listAll(t, s, spaces.EventFilter{
		Repos:       []syntax.DID{external},
		Collections: []syntax.NSID{likeCollection},
	}))
	remote, err = s.GetRemoteRepo(ctx, space, external)
	require.NoError(t, err)
	require.Equal(t, rev3, remote.SyncedRev)
	require.False(t, remote.Behind())

	// Deleting the space drops the fetched records, and every record's
	// event, with it.
	require.NoError(t, s.DeleteSpace(ctx, space))
	require.Equal(t, []string{
		"deleted " + string(space),
	}, commitKeys(t, listAll(t, s, spaces.EventFilter{})))
}

// TestDeletesLeaveNoRecordRow is S6: a deleted record's row goes, and its
// delete lives on in the oplog and the event log instead of a soft-deleted
// row every read has to skip.
func TestDeletesLeaveNoRecordRow(t *testing.T) {
	d := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	ctx := t.Context()
	space, err := s.CreateSpace(
		ctx, orgID, groupType, "gone", spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	putNote(t, s, space, alice, noteCollection, "a", "one")
	require.NoError(t, s.DeleteRecord(ctx, space, alice, noteCollection, "a"))

	var rows int64
	require.NoError(t, d.Raw("SELECT COUNT(*) FROM space_records").Scan(&rows).Error)
	require.Zero(t, rows)
	require.Equal(t, []string{alice.String() + " " + noteCollection.String() + "/a delete"},
		commitKeys(t, listAll(t, s, spaces.EventFilter{})))
}

// A record written again after its delete is one event, a create at the new
// write's seq, which names no version before it.
func TestEventsRecreateAfterDelete(t *testing.T) {
	s, space := newOplogSpace(t)
	ctx := t.Context()
	putNote(t, s, space, alice, noteCollection, "a", "one")
	require.NoError(t, s.DeleteRecord(ctx, space, alice, noteCollection, "a"))
	deleted := listAll(t, s, spaces.EventFilter{})
	require.Len(t, deleted, 1)

	putNote(t, s, space, alice, noteCollection, "a", "two")
	events := listAll(t, s, spaces.EventFilter{})
	require.Equal(t, []string{alice.String() + " " + noteCollection.String() + "/a create"},
		commitKeys(t, events))
	require.Greater(t, events[0].EventSeq(), deleted[0].EventSeq())

	page, err := s.ListRepoOps(ctx, space, alice, "", 10)
	require.NoError(t, err)
	require.Len(t, page.Ops, 3)
	require.False(t, page.Ops[2].Prev.Defined(), "the delete left no version to replace")
}

// woken reports whether wait, taken from the store's EventLog before a
// change, has been closed by it.
func woken(wait <-chan struct{}) bool {
	select {
	case <-wait:
		return true
	default:
		return false
	}
}

// newListeningStore returns a store whose event log sequences on the store's
// own events, as pear runs it, with the queue those are dispatched on. The
// queue is running.
func newListeningStore(t *testing.T) (*spaces.Store, *gorm.DB, *jobs.Queue) {
	t.Helper()
	db := db_testutil.NewDB(t, spaces.Models())
	require.NoError(t, jobs.Migrate(t.Context(), db))
	q, err := jobs.New(db, jobs.WithPollInterval(100*time.Millisecond))
	require.NoError(t, err)
	events := spaceevents.New(q)
	s := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(db), spaces_testutil.WithEvents(events))
	s.Events().Listen(events)
	jobstest.Run(t, q)
	return s, db, q
}

// sequencedEvents lists the events in the log without sequencing it first.
func sequencedEvents(t *testing.T, s *spaces.Store) []spaces.Event {
	t.Helper()
	events, err := s.ListEvents(t.Context(), spaces.EventFilter{}, 0, 1000)
	require.NoError(t, err)
	return events
}

func TestEventLogListenerSequencesAfterCommit(t *testing.T) {
	s, _, q := newListeningStore(t)
	space := createSpace(t, s, "listen")
	external := syntax.DID("did:plc:external")
	rev := syntax.NewTIDClock(0).Next()

	// Each change that adds an event is numbered, and readers woken, with
	// nobody asking for it.
	wait := s.Events().Wait()
	putNote(t, s, space, alice, noteCollection, "a", "one")
	jobstest.Drain(t, q)
	require.True(t, woken(wait))
	require.Len(t, sequencedEvents(t, s), 1)

	require.NoError(t, s.RegisterRemoteWrite(t.Context(), space, external, rev, []byte("digest")))
	jobstest.Drain(t, q)
	wait = s.Events().Wait()
	require.NoError(t, s.ApplyRemoteSync(t.Context(), space, external, spaces.RemoteSync{
		Ops:     []spaces.RemoteOp{remoteNote(t, rev, "x", "one")},
		Rev:     rev,
		Rebuild: true,
	}))
	jobstest.Drain(t, q)
	require.True(t, woken(wait))
	require.Len(t, sequencedEvents(t, s), 2)

	wait = s.Events().Wait()
	require.NoError(t, s.DeleteSpace(t.Context(), space))
	jobstest.Drain(t, q)
	require.True(t, woken(wait))
	require.Equal(t, []string{"deleted " + string(space)}, commitKeys(t, sequencedEvents(t, s)))

	// A WithTx copy shares the log.
	require.Same(t, s.Events(), s.WithTx(nil).Events())
}

// A write inside a transaction its caller owns, as a space's creation
// through spacepolicy.Lifecycle is, is not looked for until that commits.
func TestEventLogCallerOwnedTransaction(t *testing.T) {
	s, db, q := newListeningStore(t)
	space := createSpace(t, s, "owned")
	jobstest.Drain(t, q)

	wait := s.Events().Wait()
	tx := db.Begin()
	require.NoError(t, tx.Error)
	_, _, err := s.WithTx(tx).PutRecord(t.Context(), space, alice, noteCollection, "a",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "one"}))
	require.NoError(t, err)
	var visible int64
	require.NoError(t, db.Table("river_job").
		Where("state NOT IN ?", []string{"completed"}).Count(&visible).Error)
	require.Zero(t, visible, "nothing is dispatched before the caller commits")
	require.False(t, woken(wait))

	require.NoError(t, tx.Commit().Error)
	jobstest.Drain(t, q)
	require.True(t, woken(wait))
	require.Equal(t,
		[]string{string(alice) + " " + string(noteCollection) + "/a create"},
		commitKeys(t, sequencedEvents(t, s)))
}

func TestEventLogNoWakeWhenNothingNumbered(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	space := createSpace(t, s, "quiet")
	putNote(t, s, space, alice, noteCollection, "a", "one")

	wait := s.Events().Wait()
	head, err := s.Events().Sequence(t.Context())
	require.NoError(t, err)
	require.True(t, woken(wait), "numbering an event wakes readers")

	wait = s.Events().Wait()
	again, err := s.Events().Sequence(t.Context())
	require.NoError(t, err)
	require.Equal(t, head, again)
	require.False(t, woken(wait))
}

func createSpace(t *testing.T, s *spaces.Store, skey syntax.RecordKey) habitat_syntax.SpaceURI {
	t.Helper()
	space, err := s.CreateSpace(
		t.Context(), orgID, groupType, skey, spaces.Policy{Type: spaces.PolicyMemberSpace})
	require.NoError(t, err)
	return space
}
