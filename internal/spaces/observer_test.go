package spaces_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
	notify_testutil "github.com/habitat-network/habitat/internal/notify/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// observedRow is what a test observer writes in the write's transaction, to
// show its own writes commit or roll back with the batch.
type observedRow struct {
	ID   uint `gorm:"primaryKey"`
	Rkey string
}

// observerDB is a database with the spaces tables and observedRow: Postgres
// when HABITAT_TEST_PGURL is set, SQLite otherwise.
func observerDB(t *testing.T) *gorm.DB {
	t.Helper()
	models := []any{&observedRow{}}
	if os.Getenv(keyvaltest.PGURLEnv) == "" {
		return db_testutil.NewDB(t, spaces.Models(), models)
	}
	d := keyvaltest.NewDB(t)
	require.NoError(t, db.Migrate(t.Context(), d, nil, spaces.Models(), models))
	return d
}

// observerFunc is a [spaces.WriteObserver] made from a function.
type observerFunc func(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	ops []spaces.ObservedOp,
) error

func (f observerFunc) ObserveWrites(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	ops []spaces.ObservedOp,
) error {
	return f(ctx, tx, space, repo, ops)
}

// observedBatch is one call of a [batchLog].
type observedBatch struct {
	Space habitat_syntax.SpaceURI
	Repo  syntax.DID
	Ops   []spaces.ObservedOp
}

// batchLog is a [spaces.WriteObserver] that keeps every batch it sees, writes
// an observedRow per op in the batch's transaction, and fails with err when
// err is set.
type batchLog struct {
	batches []observedBatch
	err     error
}

func (l *batchLog) ObserveWrites(
	_ context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	ops []spaces.ObservedOp,
) error {
	l.batches = append(l.batches, observedBatch{Space: space, Repo: repo, Ops: ops})
	for _, op := range ops {
		if err := tx.Create(&observedRow{Rkey: op.Rkey.String()}).Error; err != nil {
			return err
		}
	}
	return l.err
}

func observedRkeys(t *testing.T, d *gorm.DB) []string {
	t.Helper()
	var rkeys []string
	require.NoError(t, d.Model(&observedRow{}).Order("id").Pluck("rkey", &rkeys).Error)
	return rkeys
}

func newObservedStore(
	t *testing.T, o spaces.WriteObserver, opts ...spaces_testutil.Option,
) (*spaces.Store, *gorm.DB, habitat_syntax.SpaceURI) {
	t.Helper()
	d := observerDB(t)
	opts = append([]spaces_testutil.Option{
		spaces_testutil.WithDB(d), spaces_testutil.WithWriteObserver(o),
	}, opts...)
	s := spaces_testutil.NewTestStore(t, opts...)
	uri, err := s.CreateSpace(
		t.Context(), orgID, groupType, "observed", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	return s, d, uri
}

func noteWrite(t *testing.T, action spaces.WriteAction, rkey, text string) spaces.Write {
	t.Helper()
	w := spaces.Write{Action: action, Collection: noteCollection, Rkey: syntax.RecordKey(rkey)}
	if action != spaces.WriteDelete {
		w.Value = spaces_testutil.MustMarshalRecord(t, map[string]any{"text": text})
	}
	return w
}

// TestWriteObserverSeesEachBatchOnce pins that a batch is observed exactly
// once whichever store copy applies it: the root store, one bound to a
// caller's transaction, and one in a transaction whose notifications are
// deferred.
func TestWriteObserverSeesEachBatchOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := &batchLog{}
	s, d, uri := newObservedStore(t, log)

	_, err := s.ApplyWrites(
		ctx,
		uri,
		alice,
		[]spaces.Write{noteWrite(t, spaces.WriteCreate, "root", "a")},
	)
	require.NoError(t, err)
	require.Len(t, log.batches, 1, "root store")

	require.NoError(t, d.Transaction(func(tx *gorm.DB) error {
		_, err := s.WithTx(tx).ApplyWrites(ctx, uri, alice,
			[]spaces.Write{noteWrite(t, spaces.WriteCreate, "withtx", "b")})
		return err
	}))
	require.Len(t, log.batches, 2, "store bound with WithTx")

	require.NoError(t, d.Transaction(func(tx *gorm.DB) error {
		end := s.DeferNotifications(tx)
		defer end(ctx, true)
		// A copy made before the scope, rebound inside it, as another
		// component's store would be.
		_, err := s.WithTx(d).WithTx(tx).ApplyWrites(ctx, uri, alice,
			[]spaces.Write{noteWrite(t, spaces.WriteCreate, "deferred", "c")})
		return err
	}))
	require.Len(t, log.batches, 3, "store in a DeferNotifications scope")

	for i, rkey := range []string{"root", "withtx", "deferred"} {
		b := log.batches[i]
		require.Equal(t, uri, b.Space)
		require.Equal(t, alice, b.Repo)
		require.Len(t, b.Ops, 1)
		require.Equal(t, syntax.RecordKey(rkey), b.Ops[0].Rkey)
	}
	require.Equal(t, []string{"root", "withtx", "deferred"}, observedRkeys(t, d))
}

// TestWriteObserverOps pins what each op of a batch carries: puts resolved
// to creates and updates, the value written, and the value replaced or
// deleted.
func TestWriteObserverOps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := &batchLog{}
	s, _, uri := newObservedStore(t, log)

	_, err := s.ApplyWrites(ctx, uri, alice, []spaces.Write{
		noteWrite(t, spaces.WriteCreate, "a", "one"),
		noteWrite(t, spaces.WritePut, "b", "two"),
	})
	require.NoError(t, err)
	_, err = s.ApplyWrites(ctx, uri, alice, []spaces.Write{
		noteWrite(t, spaces.WriteUpdate, "a", "one again"),
		noteWrite(t, spaces.WritePut, "b", "two again"),
		noteWrite(t, spaces.WriteCreate, "c", "three"),
	})
	require.NoError(t, err)
	err = s.DeleteRecord(ctx, uri, alice, noteCollection, "c")
	require.NoError(t, err)
	require.Len(t, log.batches, 3)

	type want struct {
		action      spaces.WriteAction
		rkey        string
		value, prev string // JSON; empty when absent
	}
	check := func(got []spaces.ObservedOp, wants ...want) {
		t.Helper()
		require.Len(t, got, len(wants))
		for i, w := range wants {
			op := got[i]
			require.Equal(t, w.action, op.Action, "op %d", i)
			require.Equal(t, noteCollection, op.Collection, "op %d", i)
			require.Equal(t, syntax.RecordKey(w.rkey), op.Rkey, "op %d", i)
			if w.value == "" {
				require.Nil(t, op.Value, "op %d value", i)
			} else {
				require.JSONEq(t, w.value, string(op.Value), "op %d value", i)
			}
			if w.prev == "" {
				require.Nil(t, op.Prev, "op %d prev", i)
			} else {
				require.JSONEq(t, w.prev, string(op.Prev), "op %d prev", i)
			}
		}
	}
	check(log.batches[0].Ops,
		want{action: spaces.WriteCreate, rkey: "a", value: `{"text":"one"}`},
		want{action: spaces.WriteCreate, rkey: "b", value: `{"text":"two"}`},
	)
	check(log.batches[1].Ops,
		want{
			action: spaces.WriteUpdate, rkey: "a",
			value: `{"text":"one again"}`, prev: `{"text":"one"}`,
		},
		want{
			action: spaces.WriteUpdate, rkey: "b",
			value: `{"text":"two again"}`, prev: `{"text":"two"}`,
		},
		want{action: spaces.WriteCreate, rkey: "c", value: `{"text":"three"}`},
	)
	check(log.batches[2].Ops,
		want{action: spaces.WriteDelete, rkey: "c", prev: `{"text":"three"}`},
	)
}

// TestWriteObserverNotCalledForNoop pins that a batch that changes nothing,
// and so takes no revision, is not observed, and that ops which change
// nothing are left out of a batch that does.
func TestWriteObserverNotCalledForNoop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := &batchLog{}
	s, _, uri := newObservedStore(t, log)
	_, err := s.ApplyWrites(
		ctx,
		uri,
		alice,
		[]spaces.Write{noteWrite(t, spaces.WriteCreate, "a", "one")},
	)
	require.NoError(t, err)

	require.NoError(t, s.DeleteRecord(ctx, uri, alice, noteCollection, "absent"))
	_, err = s.ApplyWrites(
		ctx,
		uri,
		alice,
		[]spaces.Write{noteWrite(t, spaces.WritePut, "a", "one")},
	)
	require.NoError(t, err)
	require.Len(t, log.batches, 1, "no batch for writes that change nothing")

	_, err = s.ApplyWrites(ctx, uri, alice, []spaces.Write{
		noteWrite(t, spaces.WritePut, "a", "one"),
		noteWrite(t, spaces.WriteCreate, "b", "two"),
	})
	require.NoError(t, err)
	require.Len(t, log.batches, 2)
	require.Len(t, log.batches[1].Ops, 1, "the unchanged record is no op")
	require.Equal(t, syntax.RecordKey("b"), log.batches[1].Ops[0].Rkey)
}

// TestWriteObserverRunsAfterTheOpsAreStored pins that the observer reads the
// batch's records in its transaction.
func TestWriteObserverRunsAfterTheOpsAreStored(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var s *spaces.Store
	var seen map[string]any
	s, _, uri := newObservedStore(t, observerFunc(func(
		ctx context.Context,
		tx *gorm.DB,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		ops []spaces.ObservedOp,
	) error {
		rec, err := s.WithTx(tx).GetRecord(ctx, space, repo, ops[0].Collection, ops[0].Rkey)
		if err != nil {
			return err
		}
		seen = rec.Value
		return nil
	}))
	_, err := s.ApplyWrites(
		ctx,
		uri,
		alice,
		[]spaces.Write{noteWrite(t, spaces.WriteCreate, "a", "one")},
	)
	require.NoError(t, err)
	require.Equal(t, "one", seen["text"])
}

// TestWriteObserverErrorRollsBack pins that an observer's error fails the
// batch: no record is stored, nothing the observer wrote stays, and no syncer
// is told.
func TestWriteObserverErrorRollsBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	errObserver := errors.New("observer failed")
	log := &batchLog{}
	notifier := &notify_testutil.TestNotifier{}
	s, d, uri := newObservedStore(t, log, spaces_testutil.WithNotifier(notifier))
	_, err := s.ApplyWrites(
		ctx,
		uri,
		alice,
		[]spaces.Write{noteWrite(t, spaces.WriteCreate, "a", "one")},
	)
	require.NoError(t, err)
	require.Len(t, notifier.Writes, 1)
	before, _, err := s.RepoSnapshot(ctx, uri, alice)
	require.NoError(t, err)

	log.err = errObserver
	_, err = s.ApplyWrites(ctx, uri, alice, []spaces.Write{
		noteWrite(t, spaces.WriteCreate, "b", "two"),
		noteWrite(t, spaces.WriteDelete, "a", ""),
	})
	require.ErrorIs(t, err, errObserver)
	_, err = s.GetRecord(ctx, uri, alice, noteCollection, "b")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
	_, err = s.GetRecord(ctx, uri, alice, noteCollection, "a")
	require.NoError(t, err, "the delete rolled back too")
	after, _, err := s.RepoSnapshot(ctx, uri, alice)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Len(t, notifier.Writes, 1)
	require.Equal(t, []string{"a"}, observedRkeys(t, d))
}

// TestWriteObserverRollsBackWithCallerTx pins that the observer runs in the
// write's transaction: when a caller's transaction holding the write rolls
// back, what the observer wrote goes with it.
func TestWriteObserverRollsBackWithCallerTx(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := &batchLog{}
	s, d, uri := newObservedStore(t, log)
	errRollback := errors.New("rollback")

	err := d.Transaction(func(tx *gorm.DB) error {
		_, err := s.WithTx(tx).ApplyWrites(ctx, uri, alice,
			[]spaces.Write{noteWrite(t, spaces.WriteCreate, "a", "one")})
		require.NoError(t, err)
		require.Equal(t, []string{"a"}, observedRkeys(t, tx), "visible inside the transaction")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	require.Len(t, log.batches, 1)
	require.Empty(t, observedRkeys(t, d))
	_, err = s.GetRecord(ctx, uri, alice, noteCollection, "a")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound)
}

// TestWriteObserverSeesImportAndClear pins that a repo import and a repo
// clear, which write through the same path, are observed like any batch.
func TestWriteObserverSeesImportAndClear(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := &batchLog{}
	s, _, uri := newObservedStore(t, log)
	_, err := s.ApplyWrites(ctx, uri, alice, []spaces.Write{
		noteWrite(t, spaces.WriteCreate, "stale", "old"),
		noteWrite(t, spaces.WriteCreate, "kept", "before"),
	})
	require.NoError(t, err)

	err = s.ImportRepo(ctx, uri, alice, []spaces.ImportedRecord{
		{
			Collection: noteCollection, Rkey: "kept",
			Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "after"}),
		},
		{
			Collection: noteCollection, Rkey: "new",
			Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "fresh"}),
		},
	})
	require.NoError(t, err)
	require.Len(t, log.batches, 2)
	imported := log.batches[1]
	require.Equal(t, uri, imported.Space)
	require.Equal(t, alice, imported.Repo)
	actions := map[string]spaces.WriteAction{}
	for _, op := range imported.Ops {
		actions[op.Rkey.String()] = op.Action
	}
	require.Equal(t, map[string]spaces.WriteAction{
		"stale": spaces.WriteDelete,
		"kept":  spaces.WriteUpdate,
		"new":   spaces.WriteCreate,
	}, actions)

	require.NoError(t, s.ClearRepo(ctx, uri, alice))
	require.Len(t, log.batches, 3)
	cleared := log.batches[2]
	require.Len(t, cleared.Ops, 2)
	for _, op := range cleared.Ops {
		require.Equal(t, spaces.WriteDelete, op.Action)
		require.Nil(t, op.Value)
		require.NotNil(t, op.Prev)
	}
}
