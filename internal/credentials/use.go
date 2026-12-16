package credentials

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/habitat-network/habitat/internal/httpx"
)

// maxProxyBody caps a proxied request body, which is held in memory so the
// provider's Authorize may read it and a retry may replay it. A variable so
// tests can lower it.
var maxProxyBody int64 = 32 << 20

// lastUsedInterval is the least time between last_used_at writes for a
// connection.
const lastUsedInterval = time.Minute

var (
	// ErrHostNotAllowed is returned when a proxied request's URL is not on one
	// of the provider's hosts, or uses a scheme the consumer may not use.
	ErrHostNotAllowed = errors.New("credentials: host not allowed")
	// ErrHeaderNotAllowed is returned when a proxied request carries its own
	// credentials: an Authorization, Cookie or Proxy-Authorization header, or
	// a user in its URL.
	ErrHeaderNotAllowed = errors.New("credentials: header not allowed")

	errBodyTooLarge = errors.New("credentials: request body too large")
)

// Details of proxy, token and verify events.
const (
	denyHost           = "host_not_allowed"
	denyHeader         = "header_not_allowed"
	denyBadSignature   = "invalid_signature"
	detailUpstream     = "upstream_error"
	detailAuthorize    = "authorize_failed"
	detailHosts        = "hosts_failed"
	detailExport       = "export_failed"
	detailNotExpiring  = "not_expiring"
	detailVerifyFailed = "verify_failed"
)

// callerAuthHeaders are the request headers a caller may not set: the
// provider's Authorize is the only source of credentials.
var callerAuthHeaders = []string{"Authorization", "Cookie", "Proxy-Authorization"}

// Token is a short-lived access token exported to a consumer.
type Token struct {
	AccessToken, TokenType string
	ExpiresAt              time.Time
}

// clientFor returns the client for consumer's outbound requests: internal
// consumers may reach private hosts, others only public ones.
func (s *Store) clientFor(c ConsumerID) *http.Client {
	if c.Internal() {
		return s.private
	}
	return s.public
}

// Transport returns a RoundTripper that sends requests with the connection's
// credential applied, for u. It authorizes u for ActionProxy now and again on
// every RoundTrip, so a revoked grant takes effect on the next request.
//
// RoundTrip refuses URLs outside the provider's hosts (ErrHostNotAllowed) and
// requests carrying their own credentials (ErrHeaderNotAllowed). It never
// follows redirects: a 3xx response is returned as is. A caller that wraps
// the transport in an http.Client must set CheckRedirect to return
// http.ErrUseLastResponse, or the client would follow a redirect itself,
// through this transport, to wherever the provider points it (the host check
// still applies to that request, but the caller asked for none of it).
func (s *Store) Transport(ctx context.Context, u Use) (http.RoundTripper, error) {
	if _, err := s.authorize(ctx, u, ActionProxy); err != nil {
		return nil, err
	}
	return &proxyTransport{s: s, u: u}, nil
}

type proxyTransport struct {
	s *Store
	u Use
}

// RoundTrip implements http.RoundTripper. See Store.Transport.
func (t *proxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	s, ctx := t.s, req.Context()

	row, err := s.authorize(ctx, t.u, ActionProxy)
	if err != nil {
		return nil, err
	}
	client := s.clientFor(t.u.Consumer)
	p, src, err := s.freshWith(ctx, client, row, false)
	if err != nil {
		return nil, err
	}
	rules, err := p.Hosts(src.Params, src.Integration.Config)
	if err != nil {
		t.record(ctx, req, outcomeError, detailHosts)
		return nil, errors.New("credentials: provider hosts failed")
	}
	if detail, err := t.check(req, rules); err != nil {
		t.record(ctx, req, outcomeDenied, detail)
		return nil, err
	}
	body, err := readBody(req)
	if err != nil {
		return nil, err
	}

	resp, detail, err := t.send(ctx, req, body, rules, row, p, src, client)
	if err == nil && resp.StatusCode == http.StatusUnauthorized && canRefresh(p, row) {
		resp, detail, err = t.retry(ctx, req, body, rules, resp, row, p, src, client)
	}
	if err != nil {
		if detail != "" {
			t.record(ctx, req, outcomeError, detail)
		}
		return nil, err
	}
	resp.Header.Del("Set-Cookie")
	// The response's Request is the one sent, which holds the credential.
	resp.Request = req
	t.record(ctx, req, outcomeOK, "")
	s.touch(ctx, ConnectionID(row.ID))
	return resp, nil
}

// check applies the request rules that need no credential.
func (t *proxyTransport) check(req *http.Request, rules []HostRule) (string, error) {
	if err := t.checkTarget(req, rules); err != nil {
		return denyHost, err
	}
	if req.Host != "" && !strings.EqualFold(req.Host, req.URL.Host) {
		return denyHost, fmt.Errorf("%w: Host header differs from URL", ErrHostNotAllowed)
	}
	if req.URL.User != nil {
		return denyHeader, fmt.Errorf("%w: user in URL", ErrHeaderNotAllowed)
	}
	for k := range req.Header {
		for _, h := range callerAuthHeaders {
			if strings.EqualFold(k, h) {
				return denyHeader, fmt.Errorf("%w: %s", ErrHeaderNotAllowed, h)
			}
		}
	}
	return "", nil
}

// checkTarget checks the request URL's scheme and host.
func (t *proxyTransport) checkTarget(req *http.Request, rules []HostRule) error {
	switch req.URL.Scheme {
	case "https":
	case "http":
		if !t.u.Consumer.Internal() {
			return fmt.Errorf("%w: https required", ErrHostNotAllowed)
		}
	default:
		return fmt.Errorf("%w: unsupported scheme", ErrHostNotAllowed)
	}
	if !slices.ContainsFunc(rules, func(r HostRule) bool { return r.Matches(req.URL.Host) }) {
		return ErrHostNotAllowed
	}
	return nil
}

// send applies src to a clone of req carrying body and sends it. On error it
// also returns the event detail to record, if any.
func (t *proxyTransport) send(
	ctx context.Context,
	req *http.Request,
	body []byte,
	rules []HostRule,
	row connectionRow,
	p Provider,
	src Source,
	client *http.Client,
) (*http.Response, string, error) {
	out := req.Clone(ctx)
	out.Host = ""
	ours := setBody(out, body)
	if err := p.Authorize(out, src); err != nil {
		return nil, detailAuthorize, errors.New("credentials: provider authorize failed")
	}
	if ours != nil && out.Body == ours {
		// Authorize may have read the body: send it from the start.
		setBody(out, body)
	}
	if err := t.checkTarget(out, rules); err != nil {
		return nil, denyHost, err
	}
	rt, err := t.s.roundTripperFor(row, p, src, client)
	if err != nil {
		return nil, detailUpstream, err
	}
	resp, err := rt.RoundTrip(out)
	if err != nil {
		return nil, detailUpstream, err
	}
	return resp, "", nil
}

// retry handles a 401 to the first attempt: it refreshes the credential, and
// if that gave a new one, authorizes u again and sends once more. Otherwise it
// returns first.
func (t *proxyTransport) retry(
	ctx context.Context,
	req *http.Request,
	body []byte,
	rules []HostRule,
	first *http.Response,
	row connectionRow,
	p Provider,
	src Source,
	client *http.Client,
) (*http.Response, string, error) {
	closeFirst := func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(first.Body, 64<<10))
		_ = first.Body.Close()
	}
	_, src2, err := t.s.freshWith(ctx, client, row, true)
	if err != nil {
		closeFirst()
		return nil, "", err
	}
	if sameCredential(src.Credential, src2.Credential) {
		return first, "", nil
	}
	row2, err := t.s.authorize(ctx, t.u, ActionProxy)
	if err != nil {
		closeFirst()
		return nil, "", err
	}
	closeFirst()
	return t.send(ctx, req, body, rules, row2, p, src2, client)
}

func canRefresh(p Provider, row connectionRow) bool {
	_, ok := p.(Refresher)
	return ok && row.ExpiresAt != nil
}

func sameCredential(a, b Credential) bool {
	return bytes.Equal(a.Data, b.Data) && a.ExpiresAt.Equal(b.ExpiresAt)
}

func (t *proxyTransport) record(ctx context.Context, req *http.Request, outcome, detail string) {
	t.s.record(ctx, Event{
		Org: t.u.Org, Connection: t.u.Connection, Consumer: t.u.Consumer, Actor: t.u.Actor,
		Action: string(ActionProxy), Outcome: outcome, Detail: detail,
		Method: req.Method, Host: req.URL.Host, Path: req.URL.Path,
	})
}

// readBody reads req's body, up to maxProxyBody. It returns nil for a
// request with no body.
func readBody(req *http.Request) ([]byte, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}
	if req.ContentLength > maxProxyBody {
		return nil, errBodyTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(req.Body, maxProxyBody+1))
	if err != nil {
		return nil, fmt.Errorf("credentials: read request body: %w", err)
	}
	if int64(len(b)) > maxProxyBody {
		return nil, errBodyTooLarge
	}
	if b == nil {
		b = []byte{}
	}
	return b, nil
}

// setBody makes body out's body and returns it, or does nothing and returns
// nil for a request with no body.
func setBody(out *http.Request, body []byte) io.ReadCloser {
	if body == nil {
		return nil
	}
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	out.ContentLength = int64(len(body))
	out.TransferEncoding = nil
	return out.Body
}

// touch sets the connection's last_used_at, at most once per
// lastUsedInterval from this store.
func (s *Store) touch(ctx context.Context, id ConnectionID) {
	now := s.now()
	s.usedMu.Lock()
	if last, ok := s.lastUsed[id]; ok && now.Sub(last) < lastUsedInterval {
		s.usedMu.Unlock()
		return
	}
	s.lastUsed[id] = now
	s.usedMu.Unlock()
	if err := s.db.WithContext(context.WithoutCancel(ctx)).Model(&connectionRow{}).
		Where("id = ?", id).UpdateColumn("last_used_at", now.UTC()).Error; err != nil {
		slog.ErrorContext(ctx, "credentials: update last_used_at", "error", err)
	}
}

// tlsKey names a cached client-certificate transport: one per connection and
// base client, so certificates are never pooled across connections.
type tlsKey struct {
	conn   ConnectionID
	client *http.Client
}

type tlsEntry struct {
	// fingerprint identifies the credential and integration secret the
	// transport was built from; a change drops the transport.
	fingerprint [sha256.Size]byte
	rt          http.RoundTripper
}

// roundTripperFor returns the transport to send with: client's, or for a
// TLSConfigurer provider that supplies a client certificate, a cached clone
// of it presenting that certificate.
func (s *Store) roundTripperFor(
	row connectionRow,
	p Provider,
	src Source,
	client *http.Client,
) (http.RoundTripper, error) {
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	tc, ok := p.(TLSConfigurer)
	if !ok {
		return base, nil
	}
	key := tlsKey{conn: ConnectionID(row.ID), client: client}
	fp := tlsFingerprint(row, src)
	s.tlsMu.Lock()
	defer s.tlsMu.Unlock()
	old, cached := s.tlsTransports[key]
	if cached && old.fingerprint == fp {
		return old.rt, nil
	}
	cfg, err := tc.TLSConfig(src)
	if err != nil {
		return nil, errors.New("credentials: provider TLS config failed")
	}
	if cfg == nil || (len(cfg.Certificates) == 0 && cfg.GetClientCertificate == nil) {
		return base, nil
	}
	rt, err := clientCertTransport(base, cfg)
	if err != nil {
		return nil, err
	}
	if cached {
		closeIdle(old.rt)
	}
	s.tlsTransports[key] = tlsEntry{fingerprint: fp, rt: rt}
	return rt, nil
}

// tlsFingerprint digests what a provider's TLS config may derive from: the
// sealed credential and the integration secret. It is kept in memory only.
func tlsFingerprint(row connectionRow, src Source) [sha256.Size]byte {
	h := sha256.New()
	h.Write([]byte(row.CredentialEnc))
	h.Write([]byte{0})
	h.Write(src.Integration.Secret)
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out
}

// clientCertTransport clones base and overlays only cfg's client certificate
// fields on its TLS config, so a provider cannot weaken server verification.
// base must be an *http.Transport or an httpx.Transport wrapping one.
func clientCertTransport(base http.RoundTripper, cfg *tls.Config) (http.RoundTripper, error) {
	var inner *http.Transport
	instrumented := false
	switch b := base.(type) {
	case *http.Transport:
		inner = b
	case *httpx.Transport:
		inner, instrumented = b.Base(), true
	default:
		return nil, errors.New(
			"credentials: client certificates need an *http.Transport or httpx.Transport",
		)
	}
	//nolint:staticcheck // DialTLS is checked, not used.
	if inner.DialTLSContext != nil || inner.DialTLS != nil {
		return nil, errors.New("credentials: client certificates need the base TLS dialer")
	}
	clone := inner.Clone()
	tc := clone.TLSClientConfig
	if tc == nil {
		tc = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	tc.Certificates = slices.Clone(cfg.Certificates)
	tc.GetClientCertificate = cfg.GetClientCertificate
	clone.TLSClientConfig = tc
	if instrumented {
		return httpx.Instrument(clone), nil
	}
	return clone, nil
}

func closeIdle(rt http.RoundTripper) {
	if c, ok := rt.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// AccessToken exports a short-lived access token for u. A provider that is
// not a TokenExporter, or whose token does not expire, is ErrNotSupported.
func (s *Store) AccessToken(ctx context.Context, u Use) (Token, error) {
	row, err := s.authorize(ctx, u, ActionToken)
	if err != nil {
		return Token{}, err
	}
	p, src, err := s.freshWith(ctx, s.clientFor(u.Consumer), row, false)
	if err != nil {
		return Token{}, err
	}
	te, ok := p.(TokenExporter)
	if !ok {
		return Token{}, ErrNotSupported
	}
	ev := Event{
		Org: u.Org, Connection: u.Connection, Consumer: u.Consumer, Actor: u.Actor,
		Action: string(ActionToken),
	}
	tok, typ, exp, err := te.AccessToken(ctx, src)
	if err != nil {
		ev.Outcome, ev.Detail = outcomeError, detailExport
		s.record(ctx, ev)
		return Token{}, providerError("export token", err)
	}
	if exp.IsZero() {
		ev.Outcome, ev.Detail = outcomeError, detailNotExpiring
		s.record(ctx, ev)
		return Token{}, fmt.Errorf("%w: token does not expire", ErrNotSupported)
	}
	ev.Outcome = outcomeOK
	s.record(ctx, ev)
	return Token{AccessToken: tok, TokenType: typ, ExpiresAt: exp}, nil
}

// VerifyWebhook checks a webhook's signature with the connection's secret,
// for u. It returns nil, ErrInvalidSignature, or an error wrapping ErrDenied.
func (s *Store) VerifyWebhook(
	ctx context.Context,
	u Use,
	body []byte,
	headers http.Header,
) error {
	row, err := s.authorize(ctx, u, ActionVerify)
	if err != nil {
		return err
	}
	p, src, err := s.loadSource(ctx, row)
	if err != nil {
		return err
	}
	wv, ok := p.(WebhookVerifier)
	if !ok {
		return ErrNotSupported
	}
	ev := Event{
		Org: u.Org, Connection: u.Connection, Consumer: u.Consumer, Actor: u.Actor,
		Action: string(ActionVerify),
	}
	err = wv.VerifyWebhook(src, body, headers)
	switch {
	case err == nil:
		ev.Outcome = outcomeOK
		s.record(ctx, ev)
		return nil
	case errors.Is(err, ErrInvalidSignature):
		ev.Outcome, ev.Detail = outcomeDenied, denyBadSignature
		s.record(ctx, ev)
		return ErrInvalidSignature
	default:
		ev.Outcome, ev.Detail = outcomeError, detailVerifyFailed
		s.record(ctx, ev)
		return providerError("verify webhook", err)
	}
}

// providerError describes a provider's failure without its text, which may
// hold a secret, keeping only the sentinels callers switch on.
func providerError(op string, err error) error {
	for _, keep := range []error{
		context.Canceled, context.DeadlineExceeded, ErrReauthRequired, ErrInvalidSignature,
	} {
		if errors.Is(err, keep) {
			return fmt.Errorf("credentials: %s: %w", op, keep)
		}
	}
	return fmt.Errorf("credentials: %s failed", op)
}
