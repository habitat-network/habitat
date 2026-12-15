package source

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Backoff computes how long to wait before retrying. In order: the
// Retry-After header (seconds or an HTTP date), then ResetHeader clamped to
// [Floor, Ceiling], then Base*2^attempt capped at Ceiling.
type Backoff struct {
	ResetHeader    string // e.g. "X-RateLimit-Reset"
	ResetUnix      bool   // header is a unix time (true) or seconds from now (false)
	Floor, Ceiling time.Duration
	Base           time.Duration // exponential: Base * 2^attempt, capped at Ceiling
}

// Delay returns the wait before retry number attempt (0 for the first retry).
// resp may be nil (a transport error).
func (b Backoff) Delay(resp *http.Response, attempt int, now time.Time) time.Duration {
	if resp != nil {
		if d, ok := retryAfter(resp.Header.Get("Retry-After"), now); ok {
			return d
		}
		if b.ResetHeader != "" {
			if d, ok := b.reset(resp.Header.Get(b.ResetHeader), now); ok {
				return b.clamp(d)
			}
		}
	}
	return b.clamp(b.exponential(attempt))
}

func (b Backoff) reset(v string, now time.Time) (time.Duration, bool) {
	n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || n < 0 {
		return 0, false
	}
	if b.ResetUnix {
		return time.Unix(int64(n), 0).Sub(now), true
	}
	return time.Duration(n * float64(time.Second)), true
}

func (b Backoff) exponential(attempt int) time.Duration {
	d := b.Base
	for i := 0; i < attempt && d > 0; i++ {
		d *= 2
		if b.Ceiling > 0 && d >= b.Ceiling {
			return b.Ceiling
		}
		if d <= 0 { // overflow
			return b.Ceiling
		}
	}
	return d
}

func (b Backoff) clamp(d time.Duration) time.Duration {
	if b.Ceiling > 0 && d > b.Ceiling {
		d = b.Ceiling
	}
	return max(d, b.Floor)
}

func retryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(max(n, 0)) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0), true
	}
	return 0, false
}
