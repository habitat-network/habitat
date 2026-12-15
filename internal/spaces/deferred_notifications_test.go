package spaces_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	notify_testutil "github.com/habitat-network/habitat/internal/notify/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

func TestStoreDeferNotificationsSendsOnlyOnCommit(t *testing.T) {
	db := db_testutil.NewDB(t, spaces.Models())
	notifier := &notify_testutil.TestNotifier{}
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db),
		spaces_testutil.WithNotifier(notifier))
	hosted, err := s.CreateSpace(
		t.Context(), orgID, groupType, "test", spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	write := func(rkey string) []spaces.Write {
		return []spaces.Write{
			{
				Action:     spaces.WriteCreate,
				Collection: "network.habitat.note",
				Rkey:       syntax.RecordKey(rkey),
				Value:      spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
			},
		}
	}
	errRollback := errors.New("rollback")

	// The event log's wake is held back with the notifications.
	wait := s.Events().Wait()
	err = db.Transaction(func(tx *gorm.DB) error {
		end := s.DeferNotifications(tx)
		defer end(t.Context(), false)
		_, err := s.WithTx(tx).ApplyWrites(t.Context(), hosted, alice, write("k1"))
		require.NoError(t, err)
		require.Empty(t, notifier.Writes, "nothing is sent before the caller says so")
		require.False(t, woken(wait), "no reader is woken before the commit")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	require.Empty(t, notifier.Writes, "a rolled back write is never announced")
	require.False(t, woken(wait), "a rolled back write wakes no reader")

	// A committed transaction with no write wakes nobody either.
	var endIdle func(context.Context, bool)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		endIdle = s.DeferNotifications(tx)
		return nil
	}))
	endIdle(t.Context(), true)
	require.False(t, woken(wait))

	var end func(context.Context, bool)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		end = s.DeferNotifications(tx)
		// A store another component holds, bound to the same transaction,
		// defers too, inside a nested transaction (a savepoint) as well.
		other := s.WithTx(db)
		_, err := other.WithTx(tx).ApplyWrites(t.Context(), hosted, alice, write("k2"))
		require.NoError(t, err)
		return tx.Transaction(func(nested *gorm.DB) error {
			_, err := s.WithTx(nested.WithContext(t.Context())).
				ApplyWrites(t.Context(), hosted, alice, write("k3"))
			return err
		})
	}))
	require.Empty(t, notifier.Writes)
	require.False(t, woken(wait), "committed, but not yet ended")
	end(t.Context(), true)
	require.Len(t, notifier.Writes, 2)
	require.Less(t, notifier.Writes[0].Rev, notifier.Writes[1].Rev, "in the order raised")
	require.True(t, woken(wait), "ending a committed transaction wakes readers")

	// Once ended, the transaction's connection notifies as usual again.
	wait = s.Events().Wait()
	_, err = s.ApplyWrites(t.Context(), hosted, alice, write("k4"))
	require.NoError(t, err)
	require.Len(t, notifier.Writes, 3)
	require.True(t, woken(wait))
}
