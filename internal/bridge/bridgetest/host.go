package bridgetest

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/jobs"
)

// Clock is a host's clock, moved by hand. It starts at the real time: the
// kit keeps wall-clock deadlines, so it must never run behind.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a clock set to now.
func NewClock() *Clock { return &Clock{now: time.Now()} }

// Now returns the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock forward by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Host is a bridge host over an [Env], running one connector, with the River
// queue its jobs go to and its clock. The queue does not run unless a test
// runs it: tests drive jobs with [bridge.Host.RunNow].
type Host struct {
	*bridge.Host
	Queue *jobs.Queue
	Clock *Clock
}

// NewHost returns a host over deps (env.Deps, or a wrapping of them) that
// runs connector for its source, on env's queue, whose workers then work
// with it. An environment has one host. Its clock is a [Clock]; opts come
// after the clock option.
func NewHost(
	t *testing.T, env *Env, deps bridge.Deps, connector bridge.Connector, opts ...bridge.HostOption,
) *Host {
	t.Helper()
	registry := bridge.NewRegistry()
	registry.Register(connector.Source(), func(bridge.Connection) (bridge.Connector, error) {
		return connector, nil
	})
	clock := NewClock()
	host := bridge.NewHost(deps, registry, env.Queue,
		append([]bridge.HostOption{bridge.WithClock(clock.Now)}, opts...)...)
	// env.Queue's workers are registered already, and River panics on a
	// second registration: they work with the host env holds.
	require.True(t, env.host.CompareAndSwap(nil, host), "an environment has one host")
	return &Host{Host: host, Queue: env.Queue, Clock: clock}
}
