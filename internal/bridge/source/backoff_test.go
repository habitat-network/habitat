package source

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

//nolint:bodyclose // synthetic responses have no body
func TestBackoffRetryAfterSeconds(t *testing.T) {
	b := Backoff{Base: time.Second, Ceiling: time.Minute}
	require.Equal(
		t,
		30*time.Second,
		b.Delay(resp(429, "Retry-After", "30"), 5, t0),
	)
}

//nolint:bodyclose // synthetic responses have no body
func TestBackoffRetryAfterDate(t *testing.T) {
	b := Backoff{Base: time.Second}
	h := t0.Add(90 * time.Second).UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
	require.Equal(
		t,
		90*time.Second,
		b.Delay(resp(503, "Retry-After", h), 0, t0),
	)
	past := t0.Add(-time.Hour).UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
	require.Equal(t, defaultFloor, b.Delay(resp(503, "Retry-After", past), 0, t0))
}

//nolint:bodyclose // synthetic responses have no body
func TestBackoffResetHeaderClamped(t *testing.T) {
	b := Backoff{
		ResetHeader: "X-RateLimit-Reset",
		ResetUnix:   true,
		Floor:       time.Second,
		Ceiling:     15 * time.Minute,
	}
	unix := func(d time.Duration) string { return strconv.FormatInt(t0.Add(d).Unix(), 10) }
	require.Equal(
		t,
		15*time.Minute,
		b.Delay(resp(403, "X-RateLimit-Reset", unix(2*time.Hour)), 0, t0),
	)
	require.Equal(
		t,
		time.Second,
		b.Delay(resp(403, "X-RateLimit-Reset", unix(-time.Minute)), 0, t0),
	)
	require.Equal(
		t,
		5*time.Minute,
		b.Delay(resp(403, "X-RateLimit-Reset", unix(5*time.Minute)), 0, t0),
	)

	rel := Backoff{ResetHeader: "X-Reset", Ceiling: time.Minute}
	require.Equal(t, 20*time.Second, rel.Delay(resp(429, "X-Reset", "20"), 0, t0))
	// An unparseable reset header falls through to the exponential delay.
	require.Equal(t, 4*time.Second, Backoff{ResetHeader: "X-Reset", Base: 2 * time.Second}.
		Delay(resp(429, "X-Reset", "soon"), 1, t0))
}

func TestBackoffExponential(t *testing.T) {
	b := Backoff{Base: time.Second, Ceiling: 10 * time.Second}
	require.Equal(t, time.Second, b.Delay(nil, 0, t0))
	require.Equal(t, 2*time.Second, b.Delay(nil, 1, t0))
	require.Equal(t, 8*time.Second, b.Delay(nil, 3, t0))
	require.Equal(t, 10*time.Second, b.Delay(nil, 4, t0))
	require.Equal(t, 10*time.Second, b.Delay(nil, 200, t0))
	require.Equal(
		t,
		3*time.Second,
		Backoff{Base: time.Second, Floor: 3 * time.Second}.Delay(nil, 0, t0),
	)
}

//nolint:bodyclose // synthetic responses have no body
func TestBackoffRetryAfterIsBounded(t *testing.T) {
	httpDate := func(d time.Duration) string {
		return t0.Add(d).UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
	}
	capped := Backoff{Base: time.Second, Ceiling: 15 * time.Minute}
	open := Backoff{Base: time.Second}
	for name, v := range map[string]string{
		"huge":     "999999999",
		"wrapping": "10000000000",
		"max":      "9223372036854775807",
		"float":    "1e30",
		"far date": httpDate(100 * 365 * 24 * time.Hour),
	} {
		require.Equal(t, 15*time.Minute, capped.Delay(resp(429, "Retry-After", v), 0, t0), name)
		require.Equal(t, maxDelay, open.Delay(resp(429, "Retry-After", v), 0, t0), name)
	}
	// Rejected values are ignored: the exponential delay applies.
	for _, v := range []string{"-5", "NaN", "Inf", "-Inf", "+Inf", "junk"} {
		require.Equal(t, 4*time.Second, open.Delay(resp(429, "Retry-After", v), 2, t0), v)
	}
	require.Equal(
		t,
		defaultFloor,
		open.Delay(resp(429, "Retry-After", httpDate(-time.Hour)), 0, t0),
	)
	require.Equal(t, defaultFloor, open.Delay(resp(429, "Retry-After", "0"), 0, t0))
}

//nolint:bodyclose // synthetic responses have no body
func TestBackoffResetHeaderIsBounded(t *testing.T) {
	b := Backoff{ResetHeader: "X-Reset", ResetUnix: true, Ceiling: time.Hour}
	require.Equal(t, time.Hour, b.Delay(resp(429, "X-Reset", "1e300"), 0, t0))
	require.Equal(t, time.Hour, b.Delay(resp(429, "X-Reset", "9223372036854775807"), 0, t0))
	rel := Backoff{ResetHeader: "X-Reset", Ceiling: time.Hour}
	require.Equal(t, time.Hour, rel.Delay(resp(429, "X-Reset", "1e300"), 0, t0))
	require.Equal(t, time.Second, rel.Delay(resp(429, "X-Reset", "NaN"), 0, t0))
}

func TestBackoffZeroValueHasDefaults(t *testing.T) {
	var b Backoff
	require.Equal(t, defaultFloor, b.Delay(nil, 0, t0))
	require.Equal(t, defaultFloor*4, b.Delay(nil, 2, t0))
	require.Equal(t, maxDelay, b.Delay(nil, 500, t0))
	require.Equal(t, maxDelay, Backoff{Base: time.Second}.Delay(nil, 62, t0))
}
