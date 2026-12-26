package webui

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.laravel.com/session"

	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

func TestKeyvalSessionsWriteDoesNotResurrectDestroyedSession(t *testing.T) {
	ctx := t.Context()
	store := KeyvalSessions(keyval_testutil.New(t))
	const id = "0123456789012345678901234567890123456789"

	require.NoError(t, store.Write(ctx, id, []byte("first"), session.Write{}))
	require.NoError(t, store.Destroy(ctx, id))

	// A request that loaded the session before another destroyed it must
	// not bring it back.
	require.NoError(t, store.Write(ctx, id, []byte("stale"), session.Write{Existing: true}))
	got, err := store.Read(ctx, id)
	require.NoError(t, err)
	require.Nil(t, got)

	// A new session is created.
	require.NoError(t, store.Write(ctx, id, []byte("fresh"), session.Write{Existing: false}))
	got, err = store.Read(ctx, id)
	require.NoError(t, err)
	require.Equal(t, []byte("fresh"), got)
}

// However a sign-out overlaps the save of a request in flight, the session
// stays destroyed.
func TestKeyvalSessionsWriteRacingDestroy(t *testing.T) {
	ctx := t.Context()
	store := KeyvalSessions(keyval_testutil.New(t))

	for i := range 200 {
		id := session.NewID()
		require.NoError(t, store.Write(ctx, id, []byte("first"), session.Write{}))
		saved := make(chan error)
		go func() { saved <- store.Write(ctx, id, []byte("stale"), session.Write{Existing: true}) }()
		// Spread the destroy over the time a write takes.
		time.Sleep(time.Duration(i%50) * 5 * time.Microsecond)
		require.NoError(t, store.Destroy(ctx, id))
		require.NoError(t, <-saved)

		got, err := store.Read(ctx, id)
		require.NoError(t, err)
		require.Nil(t, got)
	}
}
