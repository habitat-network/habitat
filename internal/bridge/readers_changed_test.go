package bridge_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// readersLog records the spaces the host says changed readers, as the search
// indexer would be told.
type readersLog struct {
	mu     sync.Mutex
	spaces []habitat_syntax.SpaceURI
}

func (r *readersLog) NotifyReadersChanged(_ context.Context, space habitat_syntax.SpaceURI) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spaces = append(r.spaces, space)
}

// take returns what was recorded since the last take.
func (r *readersLog) take() []habitat_syntax.SpaceURI {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.spaces
	r.spaces = nil
	return out
}

// readersHarness is a host whose deps tell log of reader changes, with two
// spaces of the environment's connection and one of another connection.
type readersHarness struct {
	*harness
	log          *readersLog
	a, b, others habitat_syntax.SpaceURI
	other        bridge.Connection
}

func newReadersHarness(t *testing.T) readersHarness {
	t.Helper()
	env := bridgetest.NewEnv(t)
	log := &readersLog{}
	env.Deps.ReadersChanged = log
	s := &stub{}
	host := bridgetest.NewHost(t, env, env.Deps, newAllStub(s))
	h := &harness{t: t, env: env, stub: s, clock: host.Clock, queue: host.Queue, host: host.Host}
	other := env.NewConnection()
	r := readersHarness{
		harness: h, log: log, other: other,
		a:      createSpace(t, env.Kit(), "a", memberPolicy()),
		b:      createSpace(t, env.Kit(), "b", memberPolicy()),
		others: createSpace(t, env.KitFor(other, env.Fence), "a", memberPolicy()),
	}
	log.take()
	return r
}

func TestSuspendAndResumeTellSearchOfEverySpace(t *testing.T) {
	r := newReadersHarness(t)
	ctx, id := t.Context(), r.env.Conn.ID

	require.NoError(t, r.host.Suspend(ctx, id, "paused"))
	require.ElementsMatch(t, []habitat_syntax.SpaceURI{r.a, r.b}, r.log.take())

	require.NoError(t, r.host.Resume(ctx, id))
	require.Empty(t, r.log.take(), "resuming keeps the spaces shut until the access sync")
	require.NoError(t, r.run(bridge.AccessArgs{Connection: id}))
	require.ElementsMatch(t, []habitat_syntax.SpaceURI{r.a, r.b}, r.log.take(),
		"the access sync after resuming opens them")

	require.NoError(t, r.host.RemoveConnection(ctx, id))
	require.ElementsMatch(t, []habitat_syntax.SpaceURI{r.a, r.b}, r.log.take(),
		"removing shuts the spaces before the teardown deletes them")
	require.ErrorIs(t, r.host.Suspend(ctx, id, "paused"), bridge.ErrConnectionRemoved)
	require.Empty(t, r.log.take(), "a suspension that did not happen changes nobody's access")
}

func TestStaleSuspensionTellsSearch(t *testing.T) {
	r := newReadersHarness(t)
	now := r.clock.Now()
	r.set(r.env.Conn.ID, map[string]any{"access_synced_at": now.Add(-25 * time.Hour)})
	r.set(r.other.ID, map[string]any{"access_synced_at": now})

	require.NoError(t, r.run(bridge.WatchdogArgs{}))
	require.ElementsMatch(t, []habitat_syntax.SpaceURI{r.a, r.b}, r.log.take())
	require.NoError(t, r.run(bridge.WatchdogArgs{}))
	require.Empty(t, r.log.take(), "already suspended")

	// A fresh access sync lifts it, and search is told again.
	require.NoError(t, r.run(bridge.AccessArgs{Connection: r.env.Conn.ID}))
	require.False(t, r.conn(r.env.Conn.ID).Suspended)
	require.ElementsMatch(t, []habitat_syntax.SpaceURI{r.a, r.b}, r.log.take())
	require.NoError(t, r.run(bridge.AccessArgs{Connection: r.env.Conn.ID}))
	require.Empty(t, r.log.take(), "a sync that lifts nothing changes nobody's access")
}

func TestRevokingAFormerMembersGrantsTellsSearch(t *testing.T) {
	r := newReadersHarness(t)
	ctx, env := t.Context(), r.env
	k := env.Kit()
	require.NoError(t, k.Members(r.a).Put(ctx, []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo),
	}))
	r.log.take()

	env.RemoveMember(env.Ana.DID)
	require.NoError(t, r.run(bridge.WatchdogArgs{}))
	require.Equal(t, []habitat_syntax.SpaceURI{r.a}, r.log.take())
}
