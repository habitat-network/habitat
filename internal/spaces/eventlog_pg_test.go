package spaces_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// wakeTimeout bounds how long a test waits for a wake that crosses Postgres.
const wakeTimeout = 10 * time.Second

// listening counts the connections to d's database that hold a LISTEN.
func listening(t *testing.T, d *gorm.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, d.Raw(
		`SELECT count(*) FROM pg_stat_activity
		 WHERE datname = current_database() AND query ILIKE 'LISTEN%'`,
	).Scan(&n).Error)
	return n
}

// runEventLog runs s's event log on a listen connection of its own, as one
// pear instance does, until the test ends. It returns once the log listens:
// after the wake the log gives its readers on connecting, so that one can't
// be mistaken for a wake the test is waiting for.
func runEventLog(t *testing.T, url string, s *spaces.Store) {
	t.Helper()
	pool, err := db.ListenPool(t.Context(), url)
	require.NoError(t, err)
	ctx, stop := context.WithCancel(t.Context())
	connected := s.Events().Wait()
	done := make(chan error, 1)
	go func() { done <- s.Events().Run(ctx, pool) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-done, context.Canceled)
		pool.Close()
	})
	awaitWake(t, connected, "the event log never listened")
}

// twoInstances returns two stores on one Postgres database, each with its
// own event log running, as two pear instances have.
func twoInstances(t *testing.T) (a, b *spaces.Store, d *gorm.DB) {
	t.Helper()
	d, url := keyvaltest.NewDBWithURL(t)
	require.NoError(t, db.Migrate(t.Context(), d, nil, spaces.Models()))
	a = spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	b = spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(d))
	runEventLog(t, url, a)
	runEventLog(t, url, b)
	return a, b, d
}

func awaitWake(t *testing.T, wait <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-wait:
	case <-time.After(wakeTimeout):
		t.Fatal(msg)
	}
}

// Events one instance numbers wake the readers of every instance.
func TestEventLogPostgresWakesAnotherInstance(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Postgres")
	}
	a, b, _ := twoInstances(t)
	space := createSpace(t, a, "instances")

	wait := b.Events().Wait()
	putNote(t, a, space, alice, noteCollection, "a", "one")
	_, err := a.Events().Sequence(t.Context())
	require.NoError(t, err)
	awaitWake(t, wait, "the other instance's readers were not woken")

	// B reads what A numbered without numbering anything itself.
	events, err := b.ListEvents(t.Context(), spaces.EventFilter{}, 0, 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
}

// An instance whose listen connection drops may have missed an announcement,
// so its readers are woken once it listens again.
func TestEventLogPostgresWakesAfterReconnect(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Postgres")
	}
	a, b, d := twoInstances(t)
	space := createSpace(t, a, "reconnect")

	waitA, waitB := a.Events().Wait(), b.Events().Wait()
	require.NoError(t, d.Exec(
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		 WHERE datname = current_database() AND query ILIKE 'LISTEN%'`,
	).Error)
	awaitWake(t, waitA, "readers were not woken after the reconnect")
	awaitWake(t, waitB, "readers were not woken after the reconnect")

	// And the new connection hears announcements.
	require.Eventually(t, func() bool { return listening(t, d) == 2 },
		wakeTimeout, 20*time.Millisecond)
	wait := b.Events().Wait()
	putNote(t, a, space, alice, noteCollection, "a", "one")
	_, err := a.Events().Sequence(t.Context())
	require.NoError(t, err)
	awaitWake(t, wait, "the other instance's readers were not woken")
}
