package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
)

func TestListenPoolIsNilForSQLite(t *testing.T) {
	pool, err := db.ListenPool(t.Context(), "sqlite://"+t.TempDir()+"/test.db")
	require.NoError(t, err)
	require.Nil(t, pool)
}

func TestListenPoolRejectsABadDSN(t *testing.T) {
	_, err := db.ListenPool(t.Context(), "postgres://user@host:notaport/db")
	require.Error(t, err)
}

// A connection from the pool hears what is announced on the database.
func TestListenPoolPostgresHearsNotifications(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Postgres")
	}
	gdb, url := keyvaltest.NewDBWithURL(t)
	ctx := t.Context()
	pool, err := db.ListenPool(ctx, url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	_, err = conn.Exec(ctx, "LISTEN listen_pool_test")
	require.NoError(t, err)

	require.NoError(t, gdb.Exec(`SELECT pg_notify('listen_pool_test', 'hello')`).Error)
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	n, err := conn.Conn().WaitForNotification(waitCtx)
	require.NoError(t, err)
	require.Equal(t, "hello", n.Payload)
}
