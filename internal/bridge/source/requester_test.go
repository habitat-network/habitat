package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type mapper struct {
	until        time.Time
	config       string
	creds, trans error
}

type mapped struct{ kind string }

func (m mapped) Error() string { return m.kind }

func (m *mapper) Transient(until time.Time, cause error) error {
	m.until = until
	m.trans = cause
	return mapped{"transient"}
}

func (m *mapper) Config(reason string, cause error) error {
	m.config = reason
	return mapped{"config"}
}

func (m *mapper) Credentials(cause error) error {
	m.creds = cause
	return mapped{"credentials"}
}

type budget struct {
	waits, observed atomic.Int32
}

func (b *budget) Wait(context.Context, string, string) error { b.waits.Add(1); return nil }
func (b *budget) Observe(string, string, *http.Response)     { b.observed.Add(1) }

type sleeps struct {
	mu sync.Mutex
	ds []time.Duration
}

func (s *sleeps) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ds = append(s.ds, d)
	return nil
}

func newRequester(t *testing.T, extra ...Rule) (*Requester, *sleeps, *mapper, *budget) {
	t.Helper()
	c, err := NewClassifier(append(extra, DefaultRules()...)...)
	require.NoError(t, err)
	s, m, b := &sleeps{}, &mapper{}, &budget{}
	return &Requester{
		Client:     http.DefaultClient,
		Classifier: c,
		Backoff:    Backoff{Base: time.Second, Ceiling: time.Hour},
		Budget:     b,
		Errors:     m,
		Now:        func() time.Time { return t0 },
		Sleep:      s.sleep,
		Log:        slog.New(slog.DiscardHandler),
	}, s, m, b
}

func get(url string) func(context.Context) (*http.Request, error) {
	return func(ctx context.Context) (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	}
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterRetriesThenSucceeds(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("hi"))
	}))
	defer srv.Close()
	r, s, _, b := newRequester(t)
	resp, body, dec, err := r.Do(t.Context(), get(srv.URL))
	require.NoError(t, err)
	require.Equal(t, Decision{Success, "success"}, dec)
	require.Equal(t, "hi", string(body))
	require.Equal(t, 200, resp.StatusCode)
	require.Equal(t, []time.Duration{2 * time.Second}, s.ds)
	require.EqualValues(t, 2, b.waits.Load())
	require.EqualValues(t, 2, b.observed.Load())
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterLongRetryAfterSnoozes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "300")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	r, s, m, _ := newRequester(t)
	_, _, dec, err := r.Do(t.Context(), get(srv.URL))
	require.Equal(t, mapped{"transient"}, err)
	require.Equal(t, RateLimited, dec.Outcome)
	require.Equal(t, t0.Add(300*time.Second), m.until)
	require.Empty(t, s.ds, "no sleep")
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterGivesUpAfterMaxAttempts(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	r, s, m, _ := newRequester(t)
	r.MaxAttempts = 3
	_, _, _, err := r.Do(t.Context(), get(srv.URL))
	require.Equal(t, mapped{"transient"}, err)
	require.EqualValues(t, 3, n.Load())
	require.Len(t, s.ds, 2)
	require.Equal(t, t0.Add(4*time.Second), m.until)
}

//nolint:bodyclose // Do returns the body already read
func TestRequester401IsCredentialsAnd403IsConfig(t *testing.T) {
	var status atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	r, s, m, _ := newRequester(t)
	status.Store(401)
	_, _, _, err := r.Do(t.Context(), get(srv.URL))
	require.Equal(t, mapped{"credentials"}, err)
	require.Error(t, m.creds)
	status.Store(403)
	_, _, _, err = r.Do(t.Context(), get(srv.URL))
	require.Equal(t, mapped{"config"}, err)
	require.Equal(t, "forbidden", m.config)
	require.Empty(t, s.ds)

	// Without a mapper the error is plain and names the rule and status.
	r.Errors = nil
	_, _, _, err = r.Do(t.Context(), get(srv.URL))
	require.ErrorContains(t, err, "403")
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterFailNamesRuleAndStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	r, _, _, _ := newRequester(t)
	_, _, dec, err := r.Do(t.Context(), get(srv.URL))
	require.ErrorContains(t, err, "unmatched")
	require.ErrorContains(t, err, "418")
	require.Equal(t, Fail, dec.Outcome)
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterIgnoreIsLogged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	var buf strings.Builder
	r, _, _, _ := newRequester(t, Rule{Name: "gone", Status: []int{404}, Outcome: Ignore})
	r.Log = slog.New(slog.NewTextHandler(&buf, nil))
	resp, _, dec, err := r.Do(t.Context(), get(srv.URL+"/secret-path"))
	require.NoError(t, err)
	require.Equal(t, Decision{Ignore, "gone"}, dec)
	require.Equal(t, 404, resp.StatusCode)
	require.Contains(t, buf.String(), "rule=gone")
	require.Contains(t, buf.String(), "level=INFO")
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterTransportErrorRetriesAndHidesURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL + "/x?token=sekrit"
	srv.Close()
	r, _, _, _ := newRequester(t)
	r.Errors = nil
	_, _, _, err := r.Do(t.Context(), get(url))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "sekrit")
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterBodyOverCapFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 1<<20)
		for range 33 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	r, _, _, _ := newRequester(t)
	_, _, dec, err := r.Do(t.Context(), get(srv.URL))
	require.ErrorContains(t, err, "32 MiB")
	require.Equal(t, Fail, dec.Outcome)
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterContextWins(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	r, _, _, _ := newRequester(t)
	ctx, cancel := context.WithCancel(t.Context())
	r.Sleep = func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }
	_, _, _, err := r.Do(ctx, get(srv.URL))
	require.ErrorIs(t, err, context.Canceled)
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterBuildAndBudgetErrors(t *testing.T) {
	r, _, _, _ := newRequester(t)
	_, _, _, err := r.Do(
		t.Context(),
		func(context.Context) (*http.Request, error) { return nil, errors.New("bad") },
	)
	require.ErrorContains(t, err, "bad")
	r.Budget = failingBudget{}
	_, _, _, err = r.Do(t.Context(), get("http://127.0.0.1:1"))
	require.ErrorContains(t, err, "no budget")
}

type failingBudget struct{}

func (failingBudget) Wait(context.Context, string, string) error { return errors.New("no budget") }
func (failingBudget) Observe(string, string, *http.Response)     {}

func TestRealSleep(t *testing.T) {
	r := &Requester{}
	require.NoError(t, r.sleep(t.Context(), time.Millisecond))
	require.NoError(t, r.sleep(t.Context(), 0))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, r.sleep(ctx, time.Hour), context.Canceled)
}

type page struct {
	Items []string `json:"items"`
}

//nolint:bodyclose // Do returns the body already read
func TestDoJSONRetriesUnparseableBody(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"items":["a",`))
			return
		}
		_, _ = w.Write([]byte(`{"items":["a","b"]}`))
	}))
	defer srv.Close()
	r, s, _, _ := newRequester(t)
	got, dec, err := DoJSON[page](t.Context(), r, get(srv.URL))
	require.NoError(t, err)
	require.Equal(t, Success, dec.Outcome)
	require.Equal(t, []string{"a", "b"}, got.Items)
	require.Len(t, s.ds, 1)
}

//nolint:bodyclose // Do returns the body already read
func TestDoJSONNeverReturnsEmptyOnGarbage(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		_, _ = w.Write([]byte(`{"items":`))
	}))
	defer srv.Close()
	r, _, _, _ := newRequester(t)
	got, dec, err := DoJSON[page](t.Context(), r, get(srv.URL))
	require.Error(t, err)
	require.Equal(t, Fail, dec.Outcome)
	require.Nil(t, got.Items)
	require.EqualValues(t, 3, n.Load())
	require.NotContains(t, fmt.Sprint(err), `{"items"`, "body not echoed")
}

//nolint:bodyclose // Do returns the body already read
func TestDoJSONPropagatesRequestErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	r, _, _, _ := newRequester(t, Rule{Name: "gone", Status: []int{404}, Outcome: Ignore})
	_, _, err := DoJSON[page](t.Context(), r, get(srv.URL))
	require.Equal(t, mapped{"credentials"}, err)

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv2.Close()
	got, dec, err := DoJSON[page](t.Context(), r, get(srv2.URL))
	require.ErrorIs(t, err, ErrIgnored)
	require.Equal(t, Ignore, dec.Outcome)
	require.Nil(t, got.Items)
}

//nolint:bodyclose // Do returns the body already read
func TestDoJSONLongDelaySnoozes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "600")
		_, _ = w.Write([]byte(`nope`))
	}))
	defer srv.Close()
	r, _, m, _ := newRequester(t)
	_, _, err := DoJSON[page](t.Context(), r, get(srv.URL))
	require.Equal(t, mapped{"transient"}, err)
	require.Equal(t, t0.Add(600*time.Second), m.until)
}

const secretPath = "/bot123:SECRETTOKEN/hooks/s3cr3t?token=QUERYSECRET"

func assertRedacted(t *testing.T, err error, logs string) {
	t.Helper()
	for _, bad := range []string{"SECRETTOKEN", "s3cr3t", "QUERYSECRET", "/hooks"} {
		if err != nil {
			require.NotContains(t, err.Error(), bad)
		}
		require.NotContains(t, logs, bad)
	}
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterErrorsAndLogsCarryNoPathOrQuery(t *testing.T) {
	var status atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	for name, code := range map[string]int{
		"ignore": 404, "config": 403, "credentials": 401, "transient": 503, "fail": 418,
	} {
		t.Run(name, func(t *testing.T) {
			var buf strings.Builder
			r, _, m, _ := newRequester(t, Rule{Name: "gone", Status: []int{404}, Outcome: Ignore})
			r.Log = slog.New(slog.NewTextHandler(&buf, nil))
			r.MaxAttempts = 1
			status.Store(int32(code))
			_, _, _, err := r.Do(t.Context(), get(srv.URL+secretPath))
			assertRedacted(t, err, buf.String())
			for _, c := range []error{m.creds, m.trans} {
				assertRedacted(t, c, "")
			}
			if name != "ignore" {
				require.Error(t, err)
			}
			// Plain (unmapped) errors too.
			r.Errors = nil
			_, _, _, err = r.Do(t.Context(), get(srv.URL+secretPath))
			assertRedacted(t, err, buf.String())
		})
	}
	srv.Close()
	t.Run("transport", func(t *testing.T) {
		r, _, _, _ := newRequester(t)
		r.Errors = nil
		_, _, _, err := r.Do(t.Context(), get(srv.URL+secretPath))
		require.Error(t, err)
		assertRedacted(t, err, "")
	})
}

func TestDoJSONIgnoreIsErrIgnored(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	r, _, _, _ := newRequester(t, Rule{Name: "gone", Status: []int{404}, Outcome: Ignore})
	got, dec, err := DoJSON[page](t.Context(), r, get(srv.URL))
	require.ErrorIs(t, err, ErrIgnored)
	require.Equal(t, Decision{Ignore, "gone"}, dec)
	require.Nil(t, got.Items)
}

func TestDoJSONNullAndEmptyBodiesAreErrors(t *testing.T) {
	for name, body := range map[string]string{"null": "null", "empty": "", "blank": "  \n"} {
		t.Run(name, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					n.Add(1)
					if body == "" {
						w.WriteHeader(http.StatusNoContent)
						return
					}
					_, _ = w.Write([]byte(body))
				}),
			)
			defer srv.Close()
			r, _, _, _ := newRequester(t)
			got, dec, err := DoJSON[*page](t.Context(), r, get(srv.URL))
			require.Error(t, err)
			require.Nil(t, got)
			require.Equal(t, Fail, dec.Outcome)
			require.EqualValues(t, 3, n.Load())
		})
	}
}

func TestDoJSONCountsAttemptsOnceAcrossNesting(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// 503 first, then garbage: the budget of 3 is shared.
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("{"))
	}))
	defer srv.Close()
	r, s, _, _ := newRequester(t)
	_, _, err := DoJSON[page](t.Context(), r, get(srv.URL))
	require.Error(t, err)
	require.EqualValues(t, 3, n.Load())
	require.Len(t, s.ds, 2)

	n.Store(0)
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv2.Close()
	_, _, err = DoJSON[page](t.Context(), r, get(srv2.URL))
	require.Error(t, err)
	require.EqualValues(t, 3, n.Load())
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterReplaysPOSTBodyOnRetry(t *testing.T) {
	var bodies []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		n := len(bodies)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	r, _, _, _ := newRequester(t)
	_, _, _, err := r.Do(t.Context(), func(ctx context.Context) (*http.Request, error) {
		return http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			srv.URL,
			strings.NewReader(`{"a":1}`),
		)
	})
	require.NoError(t, err)
	require.Equal(t, []string{`{"a":1}`, `{"a":1}`}, bodies)
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterConcurrentSharedBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	r, _, _, b := newRequester(t)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _, err := r.Do(t.Context(), get(srv.URL))
			require.NoError(t, err)
		}()
	}
	wg.Wait()
	require.EqualValues(t, 16, b.waits.Load())
	require.EqualValues(t, 16, b.observed.Load())
}

//nolint:bodyclose // Do returns the body already read
func TestRequesterNilClassifierIsAnError(t *testing.T) {
	r := &Requester{}
	_, _, _, err := r.Do(t.Context(), get("http://127.0.0.1:1"))
	require.ErrorContains(t, err, "classifier")
	_, _, err = DoJSON[page](t.Context(), r, get("http://127.0.0.1:1"))
	require.ErrorContains(t, err, "classifier")
}
