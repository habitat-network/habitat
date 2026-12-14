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

func TestStoreWithDeferredNotificationsSendsOnlyWhenAsked(t *testing.T) {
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

	var send func(context.Context)
	err = db.Transaction(func(tx *gorm.DB) error {
		var held *spaces.Store
		held, send = s.WithDeferredNotifications(tx)
		_, err := held.ApplyWrites(t.Context(), hosted, alice, write("k1"))
		require.NoError(t, err)
		require.Empty(t, notifier.Writes, "nothing is sent before the caller says so")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	require.Empty(t, notifier.Writes, "a rolled back write is never announced")

	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		held, sendCommitted := s.WithDeferredNotifications(tx)
		for _, k := range []string{"k2", "k3"} {
			_, err := held.ApplyWrites(t.Context(), hosted, alice, write(k))
			require.NoError(t, err)
		}
		send = sendCommitted
		return nil
	}))
	require.Empty(t, notifier.Writes)
	send(t.Context())
	require.Len(t, notifier.Writes, 2)
	require.Less(t, notifier.Writes[0].Rev, notifier.Writes[1].Rev, "in the order raised")
}
