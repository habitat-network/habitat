package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/time/rate"
	"gorm.io/gorm"
)

const (
	// maxLimiterWait is the longest a [Limiter.Wait] blocks its caller in
	// all; a longer wait is a *SnoozeError, as the source requester treats
	// a retry delay over 60 s.
	maxLimiterWait = 60 * time.Second
	// maxPause caps a pause, so a hostile or buggy header cannot park a
	// connection for years (the source backoff's own cap).
	maxPause = 24 * time.Hour
	// pauseRereadEvery is how often a limiter reads the pauses other
	// processes wrote for its connection.
	pauseRereadEvery = 30 * time.Second
	// limiterIdle is how long a connection's limiter may go unused before
	// the host drops it.
	limiterIdle = time.Hour
	// maxSlowdowns is how many times a 429 without headers may halve a
	// policy's rate; cleanToRecover how many clean responses restore one
	// halving.
	maxSlowdowns   = 6
	cleanToRecover = 5
	// pauseWriteTimeout bounds writing a pause to bridge_state.
	pauseWriteTimeout = 5 * time.Second
	// limiterPausePrefix is the bridge_state key prefix of a policy's
	// pause, under the kit's reserved prefix.
	limiterPausePrefix = kitStatePrefix + "limiter/pause/"
	// defaultPolicy names the unlimited policy a limiter uses for a request
	// no declared policy matches.
	defaultPolicy = "default"
)

// ErrRateLimited is wrapped by the *SnoozeError [Limiter.Wait] returns when
// the wait would be too long to block on.
var ErrRateLimited = errors.New("bridge: source rate limit")

// LimitPolicy is one request budget of a source: the requests it covers,
// by method and path prefix, and their rate.
type LimitPolicy struct {
	// Name identifies the policy, e.g. "slack-tier3", "github-rest". An
	// empty name is "default".
	Name string
	// Method is the HTTP method the policy covers; "" is any.
	Method string
	// PathPrefix is the path prefix the policy covers. The matching policy
	// with the longest prefix wins, one naming the method before one that
	// does not; "" matches every path.
	PathPrefix string
	// Rate and Burst are the token bucket. A zero Rate (or rate.Inf) is
	// unlimited: only pauses apply. A Burst below 1 is 1.
	Rate  rate.Limit
	Burst int
	// RemainingHeader and ResetHeader are the response headers giving the
	// requests left and when the budget resets, e.g.
	// "X-RateLimit-Remaining" and "X-RateLimit-Reset". ResetUnix says the
	// reset is a unix time rather than seconds from now. Optional.
	RemainingHeader, ResetHeader string
	ResetUnix                    bool
}

// RateLimited is implemented by a connector whose source has request
// budgets. One without it gets one unlimited policy, which pauses (from
// Retry-After and the like) still apply to.
type RateLimited interface {
	LimitPolicies(conn Connection) []LimitPolicy
}

// policyState is a policy and what the limiter has learned of it.
type policyState struct {
	LimitPolicy
	// lim is nil for an unlimited policy.
	lim *rate.Limiter
	// slowdowns is how many times a 429 halved the rate; clean counts the
	// responses since the last 429.
	slowdowns, clean int
	pausedUntil      time.Time
}

func (p *policyState) unlimited() bool { return p.lim == nil }

// stepRate is the declared rate halved once per slowdown.
func (p *policyState) stepRate() rate.Limit {
	return p.Rate / rate.Limit(int(1)<<p.slowdowns)
}

// matches reports whether p covers the request, and how specifically.
func (p *policyState) matches(method, path string) (int, bool) {
	if p.Method != "" && !strings.EqualFold(p.Method, method) {
		return 0, false
	}
	if !strings.HasPrefix(path, p.PathPrefix) {
		return 0, false
	}
	score := 2 * len(p.PathPrefix)
	if p.Method != "" {
		score++
	}
	return score, true
}

// Limiter is a connection's request budget, shared by every job of the
// connection in one process ([Kit.Limiter]). It implements the source
// package's Budget. Token budgets are per process; pauses are also written
// to bridge_state, which every process re-reads at most every 30 s.
type Limiter struct {
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
	// db and conn are where pauses are shared; db is nil for a limiter of
	// its own ([NewLimiter]).
	db   *gorm.DB
	conn ConnectionID

	mu       sync.Mutex
	policies []*policyState
	fallback *policyState
	lastRead time.Time
	lastUsed time.Time
}

// LimiterOption configures a [Limiter].
type LimiterOption func(*Limiter)

// LimiterClock sets the clock a limiter reads and how it waits: sleep waits
// d or until ctx is done. The default is time.Now and a timer.
func LimiterClock(
	now func() time.Time, sleep func(ctx context.Context, d time.Duration) error,
) LimiterOption {
	return func(l *Limiter) {
		l.now = now
		l.sleep = sleep
	}
}

// NewLimiter returns a limiter of policies on its own, sharing its pauses
// with nobody: for a connector's tests. A host hands each kit the limiter
// of its connection.
func NewLimiter(policies []LimitPolicy, opts ...LimiterOption) *Limiter {
	l := &Limiter{now: time.Now, sleep: sleepCtx}
	for _, opt := range opts {
		opt(l)
	}
	for _, p := range policies {
		if p.Name == "" {
			p.Name = defaultPolicy
		}
		s := &policyState{LimitPolicy: p}
		if p.Rate > 0 && p.Rate != rate.Inf {
			s.lim = rate.NewLimiter(p.Rate, max(p.Burst, 1))
		}
		l.policies = append(l.policies, s)
	}
	l.fallback = &policyState{LimitPolicy: LimitPolicy{Name: defaultPolicy}}
	l.lastUsed = l.now()
	return l
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// policy returns the policy covering the request. l.mu is held.
func (l *Limiter) policy(method, path string) *policyState {
	best, bestScore := l.fallback, -1
	for _, p := range l.policies {
		if score, ok := p.matches(method, path); ok && score > bestScore {
			best, bestScore = p, score
		}
	}
	return best
}

// named returns the policy called name, or nil. l.mu is held.
func (l *Limiter) named(name string) *policyState {
	if name == "" {
		name = defaultPolicy
	}
	for _, p := range l.policies {
		if p.Name == name {
			return p
		}
	}
	if name == defaultPolicy {
		return l.fallback
	}
	return nil
}

// Wait waits until the request may be sent: for any pause of its policy,
// then for a token. It blocks for at most a minute in all; a longer wait
// returns a *SnoozeError wrapping [ErrRateLimited], which the host turns
// into a snooze of the job, and spends no token. It returns ctx's error
// once ctx is done.
func (l *Limiter) Wait(ctx context.Context, method, path string) error {
	l.mu.Lock()
	l.lastUsed = l.now()
	l.mu.Unlock()
	l.reread(ctx)
	var waited time.Duration
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.mu.Lock()
		p := l.policy(method, path)
		now, until := l.now(), p.pausedUntil
		l.mu.Unlock()
		if !until.After(now) {
			break
		}
		d := until.Sub(now)
		if waited+d > maxLimiterWait {
			return &SnoozeError{
				Until: until,
				Err:   fmt.Errorf("%w: %q paused", ErrRateLimited, p.Name),
			}
		}
		if err := l.sleep(ctx, d); err != nil {
			return err
		}
		waited += d
	}
	l.mu.Lock()
	p := l.policy(method, path)
	l.mu.Unlock()
	if p.unlimited() {
		return nil
	}
	now := l.now()
	r := p.lim.ReserveN(now, 1)
	if !r.OK() {
		return fmt.Errorf("bridge: rate limit %q allows no request", p.Name)
	}
	d := r.DelayFrom(now)
	if d <= 0 {
		return nil
	}
	if waited+d > maxLimiterWait {
		r.CancelAt(now)
		return &SnoozeError{
			Until: now.Add(d),
			Err:   fmt.Errorf("%w: %q out of requests", ErrRateLimited, p.Name),
		}
	}
	if err := l.sleep(ctx, d); err != nil {
		r.CancelAt(l.now())
		return err
	}
	return nil
}

// Observe learns from a response to the request: Retry-After pauses its
// policy; a remaining count of zero pauses it until the reset; a remaining
// count with a reset time sets its rate to what is left over the time left,
// never above the declared rate. A 429 with none of those headers halves
// the rate, and every five clean responses restore one halving.
func (l *Limiter) Observe(method, path string, resp *http.Response) {
	if resp == nil {
		return
	}
	l.mu.Lock()
	now := l.now()
	l.lastUsed = now
	p := l.policy(method, path)
	var pauseUntil time.Time
	informed := false
	if d, ok := parseRetryAfter(resp.Header.Get("Retry-After"), now); ok {
		pauseUntil, informed = now.Add(d), true
	} else if remaining, reset, ok := p.budgetHeaders(resp.Header, now); ok {
		informed = true
		switch {
		case remaining <= 0:
			pauseUntil = reset
		case !p.unlimited() && reset.After(now):
			left := rate.Limit(remaining / reset.Sub(now).Seconds())
			p.lim.SetLimitAt(now, min(left, p.stepRate()))
		}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		p.clean = 0
		if !informed && !p.unlimited() && p.slowdowns < maxSlowdowns {
			p.slowdowns++
			p.lim.SetLimitAt(now, p.stepRate())
		}
	} else if p.slowdowns > 0 {
		p.clean++
		if p.clean >= cleanToRecover {
			p.clean = 0
			p.slowdowns--
			p.lim.SetLimitAt(now, p.stepRate())
		}
	}
	name := p.Name
	l.mu.Unlock()
	if !pauseUntil.IsZero() {
		l.Pause(name, pauseUntil)
	}
}

// budgetHeaders reads p's remaining and reset headers.
func (p *policyState) budgetHeaders(h http.Header, now time.Time) (float64, time.Time, bool) {
	if p.RemainingHeader == "" || p.ResetHeader == "" {
		return 0, time.Time{}, false
	}
	remaining, ok := parseNonNegative(h.Get(p.RemainingHeader))
	if !ok {
		return 0, time.Time{}, false
	}
	n, ok := parseNonNegative(h.Get(p.ResetHeader))
	if !ok {
		return 0, time.Time{}, false
	}
	if p.ResetUnix {
		n -= float64(now.Unix())
	}
	return remaining, now.Add(capSeconds(n)), true
}

// Pause stops the requests of the named policy until until (at most 24
// hours from now), in this process at once and in others within 30 s. A
// pause is never shortened by a later one. An unknown name does nothing.
func (l *Limiter) Pause(policy string, until time.Time) {
	l.mu.Lock()
	now := l.now()
	until = minTime(until, now.Add(maxPause))
	p := l.named(policy)
	if p == nil || !until.After(p.pausedUntil) {
		l.mu.Unlock()
		return
	}
	p.pausedUntil = until
	name := p.Name
	l.mu.Unlock()
	l.share(name, until)
}

// pauseValue is a pause as bridge_state keeps it.
type pauseValue struct {
	Until time.Time `json:"until"`
}

// share writes a pause to bridge_state for the connection's other
// processes. It is host bookkeeping, not a kit write: unfenced, so a
// read-only kit's limiter shares its pauses too, and a job that lost its
// lock may still write one, which only delays requests. It takes no lock
// beyond its own bridge_state row, so it sits outside the host's lock
// order. A connection that is gone or being removed gets none. Failures
// are logged: the pause still holds in this process.
func (l *Limiter) share(name string, until time.Time) {
	if l.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), pauseWriteTimeout)
	defer cancel()
	key := limiterPausePrefix + name
	err := l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var live int64
		err := tx.Model(&Connection{}).
			Where("id = ? AND NOT (suspended AND suspend_reason = ?)", l.conn, SuspendReasonRemoved).
			Count(&live).Error
		if err != nil || live == 0 {
			return err
		}
		var rows []State
		if err := tx.Where("connection = ? AND key = ?", l.conn, key).
			Find(&rows).
			Error; err != nil {
			return err
		}
		var stored pauseValue
		if len(rows) == 1 && json.Unmarshal(rows[0].Value, &stored) == nil &&
			!until.After(stored.Until) {
			return nil
		}
		raw, err := json.Marshal(pauseValue{Until: until.UTC()})
		if err != nil {
			return err
		}
		return putState(tx, l.conn, key, raw)
	})
	if err != nil {
		slog.WarnContext(ctx, "bridge: sharing a rate limit pause",
			"connection", l.conn, "policy", name, "err", err)
	}
}

// reread applies the pauses other processes wrote for the connection, at
// most every 30 s. A failure is logged and waits for the next interval.
func (l *Limiter) reread(ctx context.Context) {
	if l.db == nil {
		return
	}
	l.mu.Lock()
	now := l.now()
	if !l.lastRead.IsZero() && now.Sub(l.lastRead) < pauseRereadEvery {
		l.mu.Unlock()
		return
	}
	l.lastRead = now
	l.mu.Unlock()
	var rows []State
	err := l.db.WithContext(ctx).
		Where("connection = ? AND substr(key, 1, ?) = ?",
			l.conn, utf8.RuneCountInString(limiterPausePrefix), limiterPausePrefix).
		Find(&rows).Error
	if err != nil {
		slog.WarnContext(ctx, "bridge: reading rate limit pauses", "connection", l.conn, "err", err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, row := range rows {
		var v pauseValue
		if json.Unmarshal(row.Value, &v) != nil {
			continue
		}
		p := l.named(strings.TrimPrefix(row.Key, limiterPausePrefix))
		if p != nil && v.Until.After(p.pausedUntil) {
			p.pausedUntil = minTime(v.Until, now.Add(maxPause))
		}
	}
}

func (l *Limiter) idleSince(now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return now.Sub(l.lastUsed)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func parseNonNegative(v string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return f, true
}

// capSeconds converts s seconds to a duration of at most maxPause, without
// overflowing; a negative s is zero.
func capSeconds(s float64) time.Duration {
	if s >= maxPause.Seconds() {
		return maxPause
	}
	return time.Duration(max(s, 0) * float64(time.Second))
}

// parseRetryAfter reads a Retry-After header: seconds or an HTTP date.
func parseRetryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if s, ok := parseNonNegative(v); ok {
		return capSeconds(s), true
	}
	if t, err := http.ParseTime(v); err == nil {
		return capSeconds(t.Sub(now).Seconds()), true
	}
	return 0, false
}

// limiterRegistry holds the limiter of each connection with a job in this
// process, dropping one unused for an hour.
type limiterRegistry struct {
	db    *gorm.DB
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error

	mu sync.Mutex
	m  map[ConnectionID]*Limiter
}

func newLimiterRegistry(
	db *gorm.DB, now func() time.Time, sleep func(ctx context.Context, d time.Duration) error,
) *limiterRegistry {
	return &limiterRegistry{db: db, now: now, sleep: sleep, m: map[ConnectionID]*Limiter{}}
}

// get returns conn's limiter, made from connector's policies when there is
// none yet.
func (r *limiterRegistry) get(conn Connection, connector Connector) *Limiter {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for id, l := range r.m {
		if l.idleSince(now) >= limiterIdle {
			delete(r.m, id)
		}
	}
	if l, ok := r.m[conn.ID]; ok {
		l.mu.Lock()
		l.lastUsed = now
		l.mu.Unlock()
		return l
	}
	var policies []LimitPolicy
	if rl, ok := connector.(RateLimited); ok {
		policies = rl.LimitPolicies(conn)
	}
	l := NewLimiter(policies, LimiterClock(r.now, r.sleep))
	l.db, l.conn = r.db, conn.ID
	r.m[conn.ID] = l
	return l
}
