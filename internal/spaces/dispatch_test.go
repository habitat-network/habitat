package spaces_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// emitted records the events a store emits, from synchronous listeners.
type emitted struct {
	created  []spaceevents.SpaceCreated
	policies []spaceevents.PolicyChanged
	deleted  []spaceevents.SpaceDeleted
	written  []spaceevents.RecordsWritten
	reported []spaceevents.RemoteWriteReported
	synced   []spaceevents.RemoteRecordsSynced
	removed  []spaceevents.WriterRemoved
}

func record[E any](into *[]E) func(context.Context, *gorm.DB, E) error {
	return func(_ context.Context, _ *gorm.DB, e E) error {
		*into = append(*into, e)
		return nil
	}
}

func (e *emitted) listen(events *spaceevents.Dispatcher) {
	events.SpaceCreated.Sync(record(&e.created))
	events.PolicyChanged.Sync(record(&e.policies))
	events.SpaceDeleted.Sync(record(&e.deleted))
	events.RecordsWritten.Sync(record(&e.written))
	events.RemoteWriteReported.Sync(record(&e.reported))
	events.RemoteRecordsSynced.Sync(record(&e.synced))
	events.WriterRemoved.Sync(record(&e.removed))
}

func TestStoreEmitsRecordsWritten(t *testing.T) {
	got := &emitted{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(got.listen))
	space := createSpace(t, s, "events")
	before, err := s.SpaceRev(t.Context(), space)
	require.NoError(t, err)

	putNote(t, s, space, owner, noteCollection, "k1", "hello")

	head, err := s.RepoHeadCommit(t.Context(), space, owner)
	require.NoError(t, err)
	after, err := s.SpaceRev(t.Context(), space)
	require.NoError(t, err)
	require.Len(t, got.written, 1)
	e := got.written[0]
	require.Equal(t, space, e.Space)
	require.Equal(t, owner, e.Repo)
	require.Equal(t, head.Rev, e.Rev.String())
	require.NotEmpty(t, e.Hash)
	require.Equal(t, after, e.SpaceRev)
	require.Equal(t, before, e.PrevSpaceRev)
	require.False(t, e.AuthorityElsewhere)
	require.Equal(t,
		[]spaceevents.RecordRef{{Collection: noteCollection, Rkey: "k1"}}, e.Records)
}

func TestStoreEmitsRecordsWrittenForASpaceHostedElsewhere(t *testing.T) {
	got := &emitted{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(got.listen))
	require.NoError(t, remoteWrite(t, s, "k1", 1))

	require.Len(t, got.written, 1)
	e := got.written[0]
	require.True(t, e.AuthorityElsewhere)
	require.Equal(t, remoteSpace, e.Space)
	require.Empty(t, e.SpaceRev, "the space's revision is its authority's to keep")
}

func TestStoreSyncListenerErrorFailsTheWrite(t *testing.T) {
	errListener := errors.New("listener failed")
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(
		func(events *spaceevents.Dispatcher) {
			events.RecordsWritten.Sync(
				func(context.Context, *gorm.DB, spaceevents.RecordsWritten) error {
					return errListener
				})
		}))
	space := createSpace(t, s, "events")

	_, _, err := s.PutRecord(t.Context(), space, owner, noteCollection, "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "hello"}))
	require.ErrorIs(t, err, errListener)
	_, err = s.GetRecord(t.Context(), space, owner, noteCollection, "k1")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound, "the write rolled back")
}

func TestStoreEmitsSpaceLifecycle(t *testing.T) {
	got := &emitted{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(got.listen))

	space := createSpace(t, s, "events")
	require.Equal(t, []spaceevents.SpaceCreated{{Space: space}}, got.created)
	require.Empty(t, got.policies, "a new space's policy is not a change of policy")

	require.NoError(t, s.SetSpacePolicy(
		t.Context(), space, spaces.Policy{Type: spaces.PolicyPersonalSpace}))
	require.Equal(t, []spaceevents.PolicyChanged{{Space: space}}, got.policies)

	require.NoError(t, s.DeleteSpace(t.Context(), space))
	require.Equal(t, []spaceevents.SpaceDeleted{{Space: space}}, got.deleted)

	// Neither a space that already exists nor one that doesn't is announced.
	require.ErrorIs(t, s.DeleteSpace(t.Context(), space), spaces.ErrSpaceNotFound)
	require.Len(t, got.deleted, 1)
}

func TestStoreEmitsRemoteEvents(t *testing.T) {
	got := &emitted{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(got.listen))
	space := createSpace(t, s, "events")
	external := syntax.DID("did:plc:external")
	clock := syntax.NewTIDClock(0)
	rev1, rev2 := clock.Next(), clock.Next()
	before, err := s.SpaceRev(t.Context(), space)
	require.NoError(t, err)

	require.NoError(t, s.RegisterRemoteWrite(t.Context(), space, external, rev2, []byte("d")))
	after, err := s.SpaceRev(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, []spaceevents.RemoteWriteReported{{
		Space: space, Repo: external, Rev: rev2, Hash: []byte("d"), Advanced: true,
		SpaceRev: after, PrevSpaceRev: before,
	}}, got.reported)

	// A report behind the known head moves nothing, and still says so, as
	// the writer's records may need fetching again.
	require.NoError(t, s.RegisterRemoteWrite(t.Context(), space, external, rev1, []byte("d")))
	require.Len(t, got.reported, 2)
	require.Equal(t, spaceevents.RemoteWriteReported{
		Space: space, Repo: external, Rev: rev1, Hash: []byte("d"),
	}, got.reported[1])

	require.NoError(t,
		s.ApplyRemoteSync(t.Context(), space, external, spaces.RemoteSync{Rev: rev2}))
	require.Equal(t, []spaceevents.RemoteRecordsSynced{
		{Space: space, Repo: external, Rev: rev2},
	}, got.synced)
}

func TestStoreEmitsWriterRemoved(t *testing.T) {
	got := &emitted{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(got.listen))
	space := createSpace(t, s, "events")
	putNote(t, s, space, owner, noteCollection, "k1", "hello")
	before, err := s.SpaceRev(t.Context(), space)
	require.NoError(t, err)

	require.NoError(t, s.RemoveWriter(t.Context(), space, owner))
	after, err := s.SpaceRev(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, []spaceevents.WriterRemoved{{
		Space: space, Repo: owner,
		SpaceRev: after, PrevSpaceRev: before,
	}}, got.removed)

	// Removing a repo that is no longer a writer changes nothing.
	require.NoError(t, s.RemoveWriter(t.Context(), space, owner))
	require.Len(t, got.removed, 1)
}

func TestStoreNoEventForAnEmptyWrite(t *testing.T) {
	got := &emitted{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithListener(got.listen))
	space := createSpace(t, s, "events")

	require.NoError(t, s.DeleteRecord(t.Context(), space, owner, noteCollection, "missing"))
	require.Empty(t, got.written)
}

func TestStoreWithTxSharesTheDispatcher(t *testing.T) {
	got := &emitted{}
	db := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(db), spaces_testutil.WithListener(got.listen))
	space := createSpace(t, s, "events")

	// The listener hears of a write made through a transaction-scoped copy,
	// inside that transaction: it rolls back here, and the record with it.
	errRollback := errors.New("roll back")
	err := db.Transaction(func(tx *gorm.DB) error {
		_, _, err := s.WithTx(tx).PutRecord(t.Context(), space, owner, noteCollection, "k1",
			spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "hello"}))
		require.NoError(t, err)
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	require.Len(t, got.written, 1)
	_, err = s.GetRecord(t.Context(), space, owner, noteCollection, "k1")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
}
