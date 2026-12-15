package source

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultFloor is the shortest delay Delay returns, so a zero-value
	// Backoff (or a Retry-After of 0) never retries in a tight loop.
	defaultFloor = time.Second
	// maxDelay caps every delay when Ceiling is not set, so a hostile or
	// buggy header cannot park a job for years.
	maxDelay = 24 * time.Hour
)

// Backoff computes how long to wait before retrying. In order: the
// Retry-After header (seconds or an HTTP date), then ResetHeader, then
// Base*2^attempt. Every result is clamped to [Floor, Ceiling]; a zero Floor
// means one second and a zero Ceiling means 24 hours. Header values that are
// negative, not finite or not numbers are ignored.
//
// Ceiling caps Retry-After and the reset header too: a Ceiling below the
// source's real rate-limit windows retries before the source allows it, and
// each early retry is another rate-limited response. Leave it zero, or set it
// no lower than the longest window the source declares.
type Backoff struct {
	ResetHeader    string // e.g. "X-RateLimit-Reset"
	ResetUnix      bool   // header is a unix time (true) or seconds from now (false)
	Floor, Ceiling time.Duration
	Base           time.Duration // exponential: Base * 2^attempt; zero means Floor
}

func (b Backoff) floor() time.Duration {
	if b.Floor > 0 {
		return b.Floor
	}
	return defaultFloor
}

func (b Backoff) ceiling() time.Duration {
	if b.Ceiling > 0 {
		return max(b.Ceiling, b.floor())
	}
	return max(maxDelay, b.floor())
}

// Delay returns the wait before retry number attempt (0 for the first retry).
// resp may be nil (a transport error).
func (b Backoff) Delay(resp *http.Response, attempt int, now time.Time) time.Duration {
	if resp != nil {
		if d, ok := b.retryAfter(resp.Header.Get("Retry-After"), now); ok {
			return b.clamp(d)
		}
		if b.ResetHeader != "" {
			if d, ok := b.reset(resp.Header.Get(b.ResetHeader), now); ok {
				return b.clamp(d)
			}
		}
	}
	return b.clamp(b.exponential(attempt))
}

// seconds converts s seconds to a duration without overflowing: anything
// above the ceiling becomes the ceiling before it is multiplied.
func (b Backoff) seconds(s float64) time.Duration {
	if s >= b.ceiling().Seconds() {
		return b.ceiling()
	}
	return time.Duration(s * float64(time.Second))
}

func parseSeconds(v string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return f, true
}

func (b Backoff) reset(v string, now time.Time) (time.Duration, bool) {
	n, ok := parseSeconds(v)
	if !ok {
		return 0, false
	}
	if b.ResetUnix {
		// Compare as seconds first: a huge value must not wrap time.Unix.
		return b.seconds(n - float64(now.Unix())), true
	}
	return b.seconds(n), true
}

func (b Backoff) exponential(attempt int) time.Duration {
	d := b.Base
	if d <= 0 {
		d = b.floor()
	}
	c := b.ceiling()
	for i := 0; i < attempt; i++ {
		if d >= c/2 {
			return c
		}
		d *= 2
	}
	return min(d, c)
}

func (b Backoff) clamp(d time.Duration) time.Duration {
	return min(max(d, b.floor()), b.ceiling())
}

func (b Backoff) retryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if s, ok := parseSeconds(v); ok {
		return b.seconds(s), true
	}
	if t, err := http.ParseTime(v); err == nil {
		if t.Before(now) {
			return 0, true
		}
		return b.seconds(t.Sub(now).Seconds()), true
	}
	return 0, false
}
