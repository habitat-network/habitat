package forwarding

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/utils"
)

// upstreamIdleTimeout is how long a forwarded call may go without a byte
// moving in either direction before it is given up on. It is not a cap on the
// whole call: a large repo or blob may stream for longer.
const upstreamIdleTimeout = 30 * time.Second

// sandboxPolicy keeps a browser from running or rendering a proxied response
// as a document of this origin, as the reference PDS does for blobs.
const sandboxPolicy = "default-src 'none'; sandbox"

var errRedirectRefused = errors.New("refusing to follow a redirect from a forwarded request")

// doer sends a request: an *http.Client or a pdsoauth.HttpClient.
type doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// withoutRedirects returns a copy of client that fails a request answered with
// a redirect instead of following it, so a host named by a DID document can't
// send pear on to another one.
func withoutRedirects(client *http.Client) *http.Client {
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errRedirectRefused
	}
	return &c
}

// touchReader calls touch whenever bytes are read through it.
type touchReader struct {
	r     io.Reader
	touch func()
}

func (t touchReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		t.touch()
	}
	return n, err
}

// forward sends r on to target through client and writes the answer to w. It
// is the one place a request leaves pear on a caller's behalf: only the
// request headers the reference PDS sends on reach the target (never cookies,
// Authorization or DPoP), auth then adds what the target needs from pear, only
// the allowlisted response headers come back (never Set-Cookie), and a failure
// is rebuilt as an XRPC error rather than passed through.
func forward(
	w http.ResponseWriter,
	r *http.Request,
	target *url.URL,
	client doer,
	auth func(http.Header),
	idleTimeout time.Duration,
) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	idle := time.AfterFunc(idleTimeout, cancel)
	defer idle.Stop()
	touch := func() { idle.Reset(idleTimeout) }

	var body io.Reader
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		body = touchReader{r: r.Body, touch: touch}
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), body)
	if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	copyAllowedRequestHeaders(req.Header, r)
	if auth != nil {
		auth(req.Header)
	}

	resp, err := client.Do(req)
	if err != nil {
		writeUnreachable(r.Context(), w, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	touch()

	if resp.StatusCode >= http.StatusBadRequest {
		writeUpstreamFailure(ctx, w, resp)
		return
	}
	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", sandboxPolicy)
	w.Header().Del("Content-Security-Policy-Report-Only")
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, touchReader{r: resp.Body, touch: touch}); err != nil {
		if utils.ShouldLog(err) {
			slog.ErrorContext(ctx, "[forwarding]: failed to copy response body", "err", err)
		}
	}
}

// writeUnreachable answers for an upstream that gave no response. ctx is the
// caller's own: if it is still live, the request ended because the upstream
// went idle or could not be reached.
func writeUnreachable(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) && ctx.Err() == nil {
		slog.WarnContext(ctx, "[forwarding]: upstream timed out", "err", err)
		httpx.WriteError(
			ctx, w, "UpstreamTimeout", "Upstream service timed out", http.StatusGatewayTimeout,
		)
		return
	}
	writeUpstreamUnreachable(ctx, w, "Upstream service unreachable", err)
}

// writeUpstreamUnreachable answers 502 UpstreamFailure, the reference PDS's
// answer when the service a request is meant for can't be found or reached.
func writeUpstreamUnreachable(ctx context.Context, w http.ResponseWriter, msg string, err error) {
	if utils.ShouldLog(err) {
		slog.ErrorContext(ctx, "[forwarding]: upstream failure", "msg", msg, "err", err)
	}
	httpx.WriteError(ctx, w, "UpstreamFailure", msg, http.StatusBadGateway)
}
