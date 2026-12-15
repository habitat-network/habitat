package source

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

const (
	maxBody         = 32 << 20
	defaultAttempts = 3
	// maxInlineWait is the longest the requester sleeps for a retry; a longer
	// delay is handed to the host as a snooze.
	maxInlineWait = 60 * time.Second
)

// Budget is the per-connection request budget (bridge.Limiter).
type Budget interface {
	Wait(ctx context.Context, method, path string) error
	Observe(method, path string, resp *http.Response)
}

// ErrorMapper turns the requester's verdicts into the connector's host error
// types, so this package does not import bridge. See bridge.SourceErrors.
type ErrorMapper interface {
	// Transient: come back at until (host: *SnoozeError).
	Transient(until time.Time, cause error) error
	// Config: someone must fix the connection (host: *ConfigError).
	Config(reason string, cause error) error
	// Credentials: the source rejected the credentials (host: *CredentialsError).
	Credentials(cause error) error
}

// Requester sends requests: budget, classify, back off, retry.
type Requester struct {
	Client     *http.Client
	Classifier *Classifier
	Backoff    Backoff
	Budget     Budget // nil: unlimited
	// Errors maps verdicts onto the host's errors. Production callers must
	// set it, to bridge.SourceErrors{}: with nil every failure is a plain
	// error, so a rate limit is retried as a failure instead of snoozed and
	// a rejected credential never suspends the connection.
	Errors      ErrorMapper
	MaxAttempts int              // <= 0: 3
	Log         *slog.Logger     // nil: slog.Default()
	Now         func() time.Time // nil: time.Now
	// Sleep waits d or until ctx is done; nil sleeps for real. Tests inject it.
	Sleep func(ctx context.Context, d time.Duration) error
}

func (r *Requester) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Requester) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

func (r *Requester) attempts() int {
	if r.MaxAttempts > 0 {
		return r.MaxAttempts
	}
	return defaultAttempts
}

func (r *Requester) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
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

func (r *Requester) transient(until time.Time, cause error) error {
	if r.Errors != nil {
		return r.Errors.Transient(until, cause)
	}
	return fmt.Errorf("source: retry after %s: %w", until.Format(time.RFC3339), cause)
}

// Do sends the request build makes, retrying per the classifier and backoff.
// build is called once per attempt, so a request with a body must rebuild it
// each time. The returned response has its body read and replaced by a reader
// over the returned bytes. Errors and logs carry the method, host, rule name
// and status, never the path, query, headers or body: paths can hold secrets.
func (r *Requester) Do(
	ctx context.Context, build func(ctx context.Context) (*http.Request, error),
) (*http.Response, []byte, Decision, error) {
	used := 0
	return r.do(ctx, build, &used)
}

// do is Do with the attempt count shared by the caller, so DoJSON's retries
// and Do's retries draw on one MaxAttempts budget.
func (r *Requester) do(
	ctx context.Context, build func(ctx context.Context) (*http.Request, error), used *int,
) (*http.Response, []byte, Decision, error) {
	if r.Classifier == nil {
		return nil, nil, Decision{
			Fail,
			"no-classifier",
		}, errors.New(
			"source: requester has no classifier",
		)
	}
	limit := r.attempts()
	for ; ; *used++ {
		attempt := *used
		if err := ctx.Err(); err != nil {
			return nil, nil, Decision{}, err
		}
		req, err := build(ctx)
		if err != nil {
			return nil, nil, Decision{Fail, "build"}, fmt.Errorf("source: build request: %w", err)
		}
		method, host, path := req.Method, req.URL.Host, req.URL.Path
		if r.Budget != nil {
			if err := r.Budget.Wait(ctx, method, path); err != nil {
				return nil, nil, Decision{}, err
			}
		}
		resp, body, err := r.send(req)
		var dec Decision
		var cause error
		switch {
		case err != nil && ctx.Err() != nil:
			return nil, nil, Decision{}, ctx.Err()
		case errors.Is(err, errTooLarge):
			return nil, nil, Decision{
				Fail,
				"too-large",
			}, fmt.Errorf(
				"source: %s %s: %w",
				method,
				host,
				err,
			)
		case err != nil:
			// Transport error or a body cut short: retry.
			dec, cause = Decision{
				Retry,
				"transport",
			}, fmt.Errorf(
				"source: %s %s: %w",
				method,
				host,
				err,
			)
			resp = nil
		default:
			if r.Budget != nil {
				r.Budget.Observe(method, path, resp)
			}
			dec = r.Classifier.Classify(resp, body)
			cause = fmt.Errorf(
				"source: %s %s: rule %q: status %d",
				method,
				host,
				dec.Rule,
				resp.StatusCode,
			)
		}

		switch dec.Outcome {
		case Success:
			return resp, body, dec, nil
		case Ignore:
			r.log().InfoContext(ctx, "source: response ignored",
				"rule", dec.Rule, "status", resp.StatusCode, "method", method, "host", host)
			return resp, body, dec, nil
		case Fail:
			return resp, body, dec, cause
		case CredentialsFailure:
			if r.Errors != nil {
				return resp, body, dec, r.Errors.Credentials(cause)
			}
			return resp, body, dec, cause
		case ConfigFailure:
			if r.Errors != nil {
				return resp, body, dec, r.Errors.Config(dec.Rule, cause)
			}
			return resp, body, dec, cause
		case Retry, RateLimited:
			delay := r.Backoff.Delay(resp, attempt, r.now())
			if attempt+1 >= limit || delay > maxInlineWait {
				return resp, body, dec, r.transient(r.now().Add(delay), cause)
			}
			if err := r.sleep(ctx, delay); err != nil {
				return nil, nil, Decision{}, err
			}
		default:
			return resp, body, dec, fmt.Errorf("source: unknown outcome %v: %w", dec.Outcome, cause)
		}
	}
}

var errTooLarge = errors.New("response body over 32 MiB")

func (r *Requester) send(req *http.Request) (*http.Response, []byte, error) {
	client := r.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, unwrapURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, nil, err
	}
	if len(body) > maxBody {
		return nil, nil, errTooLarge
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, body, nil
}

// unwrapURLError drops the URL (it may carry a token in its query) from a
// transport error.
func unwrapURLError(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) {
		if inner := ue.Unwrap(); inner != nil {
			return inner
		}
	}
	return err
}

// ErrIgnored is returned by [DoJSON] when the classifier's decision is
// Ignore (a deleted item's 404): there is no value to decode, and a zero T
// must not be read as an empty page. Match it with errors.Is; the Decision
// returned beside it names the rule.
var ErrIgnored = errors.New("source: response ignored")

// DoJSON is [Requester.Do] plus decoding the body as T. A 2xx whose body does
// not decode is retried like a transient failure, sharing MaxAttempts with
// Do's own retries; after that it is a Fail error, never a zero T. A body of
// JSON null, an empty body (a 204) and a whitespace-only body do not decode
// and fail the same way: use Do for endpoints with no body. An Ignore
// decision returns [ErrIgnored].
func DoJSON[T any](
	ctx context.Context, r *Requester, build func(ctx context.Context) (*http.Request, error),
) (T, Decision, error) {
	var zero T
	n := r.attempts()
	used := 0
	for {
		//nolint:bodyclose // Do has read the body and replaced it with a reader over bytes
		resp, body, dec, err := r.do(ctx, build, &used)
		if err != nil {
			return zero, dec, err
		}
		if dec.Outcome == Ignore {
			return zero, dec, ErrIgnored
		}
		var out T
		if string(bytes.TrimSpace(body)) != "null" && json.Unmarshal(body, &out) == nil {
			return out, dec, nil
		}
		bad := Decision{Fail, "unparseable-body"}
		if used+1 >= n {
			return zero, bad, fmt.Errorf(
				"source: response body does not parse as JSON after %d attempts",
				n,
			)
		}
		delay := r.Backoff.Delay(resp, used, r.now())
		if delay > maxInlineWait {
			return zero, bad, r.transient(
				r.now().Add(delay),
				errors.New("source: response body does not parse as JSON"),
			)
		}
		if err := r.sleep(ctx, delay); err != nil {
			return zero, Decision{}, err
		}
		used++
	}
}
