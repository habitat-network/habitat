package bridge_test

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/bridge/source"
)

// The limiter is the requester's budget.
var _ source.Budget = (*bridge.Limiter)(nil)

// sleeper is a limiter's sleep under a fake clock: it records each wait and
// moves the clock on by it.
type sleeper struct {
	mu    sync.Mutex
	clock *bridgetest.Clock
	slept []time.Duration
}

func (s *sleeper) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.slept = append(s.slept, d)
	s.mu.Unlock()
	s.clock.Advance(d)
	return nil
}

// take returns the waits since the last take.
func (s *sleeper) take() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.slept
	s.slept = nil
	return out
}

func newTestLimiter(t *testing.T, policies ...bridge.LimitPolicy) (*bridge.Limiter, *sleeper) {
	t.Helper()
	s := &sleeper{clock: bridgetest.NewClock()}
	return bridge.NewLimiter(policies, bridge.LimiterClock(s.clock.Now, s.sleep)), s
}

// observe tells l of a response to method path with status and header
// (name, value pairs).
func observe(l *bridge.Limiter, method, path string, status int, header ...string) {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	l.Observe(method, path, &http.Response{StatusCode: status, Header: h, Body: http.NoBody})
}

func requireWait(
	t *testing.T,
	l *bridge.Limiter,
	s *sleeper,
	method, path string,
	want ...time.Duration,
) {
	t.Helper()
	require.NoError(t, l.Wait(t.Context(), method, path))
	require.Equal(t, want, s.take(), "%s %s", method, path)
}

func TestLimiterPolicyByLongestPrefix(t *testing.T) {
	l, s := newTestLimiter(t,
		bridge.LimitPolicy{Name: "any"},
		bridge.LimitPolicy{Name: "api", PathPrefix: "/api/"},
		bridge.LimitPolicy{Name: "chat", Method: http.MethodPost, PathPrefix: "/api/chat."},
	)
	now := s.clock.Now()
	l.Pause("chat", now.Add(10*time.Second))
	requireWait(t, l, s, http.MethodPost, "/api/chat.postMessage", 10*time.Second)
	// The clock moved past the chat pause; pause the others.
	now = s.clock.Now()
	l.Pause("api", now.Add(5*time.Second))
	// A GET does not match the POST policy: the longest prefix it matches is /api/.
	requireWait(t, l, s, http.MethodGet, "/api/chat.postMessage", 5*time.Second)
	requireWait(t, l, s, http.MethodPost, "/api/chat.postMessage")
	l.Pause("any", s.clock.Now().Add(3*time.Second))
	requireWait(t, l, s, http.MethodGet, "/other", 3*time.Second)
	requireWait(t, l, s, http.MethodGet, "/api/users.list")
}

// A connector with no policies gets one unlimited default policy, which
// pauses still apply to.
func TestLimiterDefaultPolicyIsUnlimitedButPauses(t *testing.T) {
	l, s := newTestLimiter(t)
	for range 1000 {
		requireWait(t, l, s, http.MethodGet, "/x")
	}
	observe(l, http.MethodGet, "/x", http.StatusTooManyRequests, "Retry-After", "7")
	requireWait(t, l, s, http.MethodGet, "/y", 7*time.Second)
}

func TestLimiterRetryAfterPauses(t *testing.T) {
	l, s := newTestLimiter(t, bridge.LimitPolicy{Name: "api"})
	observe(l, http.MethodGet, "/a", http.StatusTooManyRequests, "Retry-After", "30")
	requireWait(t, l, s, http.MethodGet, "/b", 30*time.Second)
	requireWait(t, l, s, http.MethodGet, "/b")

	// An HTTP date.
	at := s.clock.Now().Add(20 * time.Second).UTC().Truncate(time.Second).Add(time.Second)
	observe(
		l,
		http.MethodGet,
		"/a",
		http.StatusServiceUnavailable,
		"Retry-After",
		at.Format(http.TimeFormat),
	)
	require.NoError(t, l.Wait(t.Context(), http.MethodGet, "/b"))
	slept := s.take()
	require.Len(t, slept, 1)
	require.InDelta(t, 21*time.Second, slept[0], float64(time.Second))

	// Junk is ignored.
	observe(l, http.MethodGet, "/a", http.StatusOK, "Retry-After", "soon")
	requireWait(t, l, s, http.MethodGet, "/b")
}

// A wait longer than a worker may block is a snooze, which the host turns
// into a River snooze; a pause is never shortened by a later, shorter one.
func TestLimiterLongWaitSnoozes(t *testing.T) {
	l, s := newTestLimiter(t, bridge.LimitPolicy{Name: "api"})
	start := s.clock.Now()
	observe(l, http.MethodGet, "/a", http.StatusTooManyRequests, "Retry-After", "300")
	observe(l, http.MethodGet, "/a", http.StatusTooManyRequests, "Retry-After", "5")
	err := l.Wait(t.Context(), http.MethodGet, "/a")
	var snooze *bridge.SnoozeError
	require.ErrorAs(t, err, &snooze)
	require.ErrorIs(t, err, bridge.ErrRateLimited)
	require.Equal(t, start.Add(300*time.Second), snooze.Until)
	require.Empty(t, s.take(), "a snooze does not block")

	// A hostile Retry-After is capped.
	observe(l, http.MethodGet, "/a", http.StatusTooManyRequests, "Retry-After", "99999999999")
	err = l.Wait(t.Context(), http.MethodGet, "/a")
	require.ErrorAs(t, err, &snooze)
	require.Equal(t, start.Add(24*time.Hour), snooze.Until)

	// A token wait over the threshold snoozes too, without spending a token.
	l2, s2 := newTestLimiter(
		t,
		bridge.LimitPolicy{Name: "slow", Rate: rate.Every(2 * time.Minute), Burst: 1},
	)
	requireWait(t, l2, s2, http.MethodGet, "/a")
	err = l2.Wait(t.Context(), http.MethodGet, "/a")
	require.ErrorAs(t, err, &snooze)
	require.Equal(t, s2.clock.Now().Add(2*time.Minute), snooze.Until)
	s2.clock.Advance(2 * time.Minute)
	requireWait(t, l2, s2, http.MethodGet, "/a")
}

func TestLimiterRemainingZeroPausesUntilReset(t *testing.T) {
	t.Run("unix", func(t *testing.T) {
		l, s := newTestLimiter(t, bridge.LimitPolicy{
			Name: "rest", Rate: 100, Burst: 10,
			RemainingHeader: "X-RateLimit-Remaining", ResetHeader: "X-RateLimit-Reset",
			ResetUnix: true,
		})
		reset := s.clock.Now().Add(40 * time.Second).Unix()
		observe(l, http.MethodGet, "/a", http.StatusOK,
			"X-RateLimit-Remaining", "0", "X-RateLimit-Reset", strconv.FormatInt(reset, 10))
		require.NoError(t, l.Wait(t.Context(), http.MethodGet, "/a"))
		slept := s.take()
		require.Len(t, slept, 1)
		require.InDelta(t, 40*time.Second, slept[0], float64(time.Second))
	})
	t.Run("seconds", func(t *testing.T) {
		l, s := newTestLimiter(t, bridge.LimitPolicy{
			Name: "rest", Rate: 100, Burst: 10,
			RemainingHeader: "X-RateLimit-Remaining", ResetHeader: "X-RateLimit-Reset",
		})
		observe(l, http.MethodGet, "/a", http.StatusOK,
			"X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "12")
		requireWait(t, l, s, http.MethodGet, "/a", 12*time.Second)
	})
	t.Run("remaining sets the rate, never above the declared one", func(t *testing.T) {
		l, s := newTestLimiter(t, bridge.LimitPolicy{
			Name: "rest", Rate: 10, Burst: 1,
			RemainingHeader: "X-RateLimit-Remaining", ResetHeader: "X-RateLimit-Reset",
		})
		requireWait(t, l, s, http.MethodGet, "/a")
		requireWait(t, l, s, http.MethodGet, "/a", 100*time.Millisecond)
		// 10 left for 100 s: one every 10 s.
		observe(l, http.MethodGet, "/a", http.StatusOK,
			"X-RateLimit-Remaining", "10", "X-RateLimit-Reset", "100")
		requireWait(t, l, s, http.MethodGet, "/a", 10*time.Second)
		// 1000 left for 1 s is above the declared 10/s.
		observe(l, http.MethodGet, "/a", http.StatusOK,
			"X-RateLimit-Remaining", "1000", "X-RateLimit-Reset", "1")
		requireWait(t, l, s, http.MethodGet, "/a", 100*time.Millisecond)
	})
}

func TestLimiterSlowsOn429AndRecovers(t *testing.T) {
	l, s := newTestLimiter(t, bridge.LimitPolicy{Name: "tier3", Rate: 10, Burst: 1})
	requireWait(t, l, s, http.MethodGet, "/a")
	requireWait(t, l, s, http.MethodGet, "/a", 100*time.Millisecond)
	observe(l, http.MethodGet, "/a", http.StatusTooManyRequests)
	requireWait(t, l, s, http.MethodGet, "/a", 200*time.Millisecond)
	observe(l, http.MethodGet, "/a", http.StatusTooManyRequests)
	requireWait(t, l, s, http.MethodGet, "/a", 400*time.Millisecond)
	// Five clean responses restore one step.
	for range 4 {
		observe(l, http.MethodGet, "/a", http.StatusOK)
	}
	requireWait(t, l, s, http.MethodGet, "/a", 400*time.Millisecond)
	observe(l, http.MethodGet, "/a", http.StatusOK)
	requireWait(t, l, s, http.MethodGet, "/a", 200*time.Millisecond)
	for range 5 {
		observe(l, http.MethodGet, "/a", http.StatusOK)
	}
	requireWait(t, l, s, http.MethodGet, "/a", 100*time.Millisecond)
	// Never above the declared rate.
	for range 20 {
		observe(l, http.MethodGet, "/a", http.StatusOK)
	}
	requireWait(t, l, s, http.MethodGet, "/a", 100*time.Millisecond)
}

func TestLimiterWaitHonoursContext(t *testing.T) {
	// Real sleeps: a cancelled context ends a token wait at once.
	l := bridge.NewLimiter(
		[]bridge.LimitPolicy{{Name: "slow", Rate: rate.Every(30 * time.Second), Burst: 1}},
	)
	require.NoError(t, l.Wait(t.Context(), http.MethodGet, "/a"))
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	require.ErrorIs(t, l.Wait(ctx, http.MethodGet, "/a"), context.DeadlineExceeded)
	require.Less(t, time.Since(start), 5*time.Second)

	// A pause too.
	l.Pause("slow", time.Now().Add(30*time.Second))
	ctx, cancel = context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, l.Wait(ctx, http.MethodGet, "/a"), context.Canceled)
}

// limitedStub is allStub declaring rate limit policies.
type limitedStub struct {
	allStub
	policies []bridge.LimitPolicy
}

func (s limitedStub) LimitPolicies(bridge.Connection) []bridge.LimitPolicy { return s.policies }

func newLimitedStub(s *stub) bridge.Connector {
	return limitedStub{
		allStub: allStub{
			baseStub{s},
			accessPart{s},
			crawlPart{s},
			fullPart{s},
			prunePart{s},
			identityPart{s},
		},
		policies: []bridge.LimitPolicy{{Name: "api", Rate: 10, Burst: 1}},
	}
}

// newLimiterHarness is a harness whose host's limiters sleep on its clock.
func newLimiterHarness(t *testing.T) (*harness, *sleeper) {
	t.Helper()
	s := &sleeper{}
	h := newHarness(t, newLimitedStub, bridge.WithLimiterSleep(s.sleep))
	s.clock = h.clock
	return h, s
}

func TestLimiterSharedAcrossKits(t *testing.T) {
	h, s := newLimiterHarness(t)
	id := h.env.Conn.ID
	var first, second *bridge.Limiter
	h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
		first = k.Limiter()
		observe(first, http.MethodGet, "/a", http.StatusTooManyRequests, "Retry-After", "30")
		return nil
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	h.stub.onCrawl = func(ctx context.Context, k *bridge.Kit) error {
		second = k.Limiter()
		return second.Wait(ctx, http.MethodGet, "/b")
	}
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	require.Same(t, first, second)
	require.Equal(t, []time.Duration{30 * time.Second}, s.take())

	// Another connection has its own budget.
	other := h.env.NewConnection()
	h.stub.onCrawl = func(ctx context.Context, k *bridge.Kit) error {
		require.NotSame(t, first, k.Limiter())
		return k.Limiter().Wait(ctx, http.MethodGet, "/b")
	}
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: other.ID}))
	require.Empty(t, s.take())
}

// A wait over the threshold ends the run as a River snooze, through the
// same path as a connector's SnoozeError.
func TestLimiterLongPauseSnoozesTheJob(t *testing.T) {
	h, s := newLimiterHarness(t)
	h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
		observe(k.Limiter(), http.MethodGet, "/a", http.StatusTooManyRequests, "Retry-After", "600")
		return k.Limiter().Wait(ctx, http.MethodGet, "/a")
	}
	err := h.run(bridge.AccessArgs{Connection: h.env.Conn.ID})
	require.InDelta(t, 600*time.Second, snoozedFor(t, err), float64(5*time.Second))
	require.Empty(t, s.take())
}

func TestLimiterPauseVisibleToOtherProcess(t *testing.T) {
	h, s := newLimiterHarness(t)
	id := h.env.Conn.ID
	registry := bridge.NewRegistry()
	registry.Register(bridgetest.SourceName, func(bridge.Connection) (bridge.Connector, error) {
		return newLimitedStub(h.stub), nil
	})
	// The other process: its own host, on the same database and clock.
	other := bridge.NewHost(h.env.Deps, registry, h.env.Queue,
		bridge.WithClock(h.clock.Now), bridge.WithLimiterSleep(s.sleep))
	wait := func(ctx context.Context, k *bridge.Kit) error {
		return k.Limiter().Wait(ctx, http.MethodGet, "/a")
	}
	h.stub.onCrawl = wait
	require.NoError(t, other.RunNow(t.Context(), bridge.CrawlArgs{Connection: id}))
	require.Empty(t, s.take())

	h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
		observe(k.Limiter(), http.MethodGet, "/a", http.StatusTooManyRequests, "Retry-After", "50")
		return nil
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))

	// Within the re-read interval the other process has not seen it.
	h.clock.Advance(time.Second)
	require.NoError(t, other.RunNow(t.Context(), bridge.CrawlArgs{Connection: id}))
	require.Empty(t, s.take())
	// After it, it has.
	h.clock.Advance(29 * time.Second)
	require.NoError(t, other.RunNow(t.Context(), bridge.CrawlArgs{Connection: id}))
	require.Equal(t, []time.Duration{20 * time.Second}, s.take())

	// The pause is the host's: a connector cannot read or overwrite it.
	_, err := h.env.Kit().State().Get(t.Context(), "kit/limiter/pause/api", new(any))
	require.ErrorIs(t, err, bridge.ErrReservedStateKey)
}

// A connection's limiter idle for an hour is dropped; the next job gets a
// fresh one.
func TestLimiterRegistryEvictsIdle(t *testing.T) {
	h, _ := newLimiterHarness(t)
	id := h.env.Conn.ID
	var got []*bridge.Limiter
	h.stub.onCrawl = func(_ context.Context, k *bridge.Kit) error {
		got = append(got, k.Limiter())
		return nil
	}
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	h.clock.Advance(59 * time.Minute)
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	h.clock.Advance(61 * time.Minute)
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	require.Len(t, got, 3)
	require.Same(t, got[0], got[1])
	require.NotSame(t, got[1], got[2])
}

// A kit built outside a host still has a limiter, unlimited.
func TestKitLimiterWithoutHost(t *testing.T) {
	env := bridgetest.NewEnv(t)
	l := env.Kit().Limiter()
	require.NotNil(t, l)
	for range 100 {
		require.NoError(t, l.Wait(t.Context(), http.MethodGet, "/a"))
	}
}
