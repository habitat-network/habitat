package credentials

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/httpx"
)

// maxProxyBody caps a proxied request body, which is held in memory so the
// provider's Authorize may read it and a retry may replay it. A variable so
// tests can lower it.
var maxProxyBody int64 = 32 << 20

// lastUsedInterval is the least time between last_used_at writes for a
// connection.
const lastUsedInterval = time.Minute

const (
	// ConsumerMCPGateway is the internal consumer ID of the MCP gateway.
	ConsumerMCPGateway ConsumerID = "pear:mcp-gateway"
	// ConsumerLLMGateway is the internal consumer ID of the LLM gateway.
	ConsumerLLMGateway ConsumerID = "pear:llm-gateway"

	internalPrefix = "pear:"
)

// Internal says whether the consumer is one of pear's own.
func (c ConsumerID) Internal() bool { return strings.HasPrefix(string(c), internalPrefix) }

// Action is something a consumer may do with a connection.
type Action string

const (
	ActionProxy  Action = "proxy"
	ActionToken  Action = "token"
	ActionVerify Action = "verify"
)

// Use names one use of a connection by a consumer. The store doesn't decide
// whether the consumer may make it: the caller does, before asking.
type Use struct {
	Org syntax.DID
	// Member is whose connection it is; "" for the org's own.
	Member     syntax.DID
	Connection ConnectionID
	Consumer   ConsumerID
	// Actor is the user on whose behalf the consumer acts, for the event
	// log. It may be empty.
	Actor syntax.DID
}

var (
	// ErrDenied is returned (wrapped) when a connection can't be used.
	ErrDenied = errors.New("credentials: denied")
	// ErrHostNotAllowed is returned when a proxied request's URL is not on one
	// of the provider's hosts, or uses a scheme the consumer may not use.
	ErrHostNotAllowed = errors.New("credentials: host not allowed")
	// ErrHeaderNotAllowed is returned when a proxied request carries its own
	// credentials: an Authorization, Cookie or Proxy-Authorization header, or
	// a user in its URL.
	ErrHeaderNotAllowed = errors.New("credentials: header not allowed")
	// ErrMethodNotAllowed is returned for TRACE, which makes a server echo
	// the request's headers, credential included, and CONNECT.
	ErrMethodNotAllowed = errors.New("credentials: method not allowed")

	errBodyTooLarge = errors.New("credentials: request body too large")
)

// Details of proxy, token and verify events.
const (
	denyNotFound       = "not_found"
	denyInactive       = "inactive"
	denyHost           = "host_not_allowed"
	denyHeader         = "header_not_allowed"
	denyBadSignature   = "invalid_signature"
	denyMethod         = "method_not_allowed"
	denyBodyTooLarge   = "body_too_large"
	denyNotSupported   = "not_supported"
	detailRefresh      = "refresh_failed"
	detailRetryRefresh = "retry_refresh_failed"
	detailRetryDenied  = "retry_denied"
	detailBody         = "body_read_failed"
	detailLoad         = "load_failed"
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

// usable returns the row of the connection u names, if it is active. It
// records why it can't be used otherwise, wrapping ErrDenied when it isn't
// there or isn't active.
func (s *Store) usable(ctx context.Context, u Use, a Action) (connectionRow, error) {
	ev := Event{
		Org: u.Org, Connection: u.Connection, Consumer: u.Consumer, Actor: u.Actor,
		Action: string(a), Outcome: outcomeDenied,
	}
	row, err := s.getRow(ctx, u.Org, u.Connection)
	switch {
	case errors.Is(err, ErrNotFound), err == nil && row.MemberDID != string(u.Member):
		ev.Detail = denyNotFound
	case err != nil:
		ev.Outcome, ev.Detail = outcomeError, detailLoad
		s.record(ctx, ev)
		return connectionRow{}, fmt.Errorf("credentials: look up connection: %w", err)
	case Status(row.Status) != StatusActive:
		ev.Detail = denyInactive
	default:
		return row, nil
	}
	s.record(ctx, ev)
	return connectionRow{}, fmt.Errorf("%w: %s", ErrDenied, ev.Detail)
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
// credential applied, for u. It looks the connection up now and again on every
// RoundTrip, so deleting it takes effect on the next request.
//
// RoundTrip refuses URLs outside the provider's hosts (ErrHostNotAllowed) and
// requests carrying their own credentials (ErrHeaderNotAllowed). It never
// follows redirects: a 3xx response is returned as is. A caller that wraps
// the transport in an http.Client must set CheckRedirect to return
// http.ErrUseLastResponse, or the client would follow a redirect itself,
// through this transport, to wherever the provider points it (the host check
// still applies to that request, but the caller asked for none of it).
func (s *Store) Transport(ctx context.Context, u Use) (http.RoundTripper, error) {
	if _, err := s.usable(ctx, u, ActionProxy); err != nil {
		return nil, err
	}
	return &proxyTransport{s: s, u: u}, nil
}

type proxyTransport struct {
	s *Store
	u Use
}

// RoundTrip implements http.RoundTripper. See Store.Transport.
//
// Once the connection is found to be usable, every way RoundTrip ends records
// an event against the consumer.
func (t *proxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	s, ctx := t.s, req.Context()

	row, err := s.usable(ctx, t.u, ActionProxy)
	if err != nil {
		return nil, err
	}
	client := s.clientFor(t.u.Consumer)
	p, src, err := s.freshWith(ctx, client, row, false)
	if err != nil {
		t.record(ctx, req, refreshOutcome(err), detailRefresh)
		return nil, err
	}
	rules, err := p.Hosts(src.Params)
	if err != nil {
		t.record(ctx, req, outcomeError, detailHosts)
		return nil, errors.New("credentials: provider hosts failed")
	}
	internal := t.u.Consumer.Internal()
	if detail, err := checkRequest(req, rules, internal); err != nil {
		t.record(ctx, req, outcomeDenied, detail)
		return nil, err
	}
	body, err := readBody(req)
	if errors.Is(err, errBodyTooLarge) {
		t.record(ctx, req, outcomeDenied, denyBodyTooLarge)
		return nil, err
	}
	if err != nil {
		t.record(ctx, req, outcomeError, detailBody)
		return nil, err
	}

	cs := credSender{
		s: s, internal: internal, rules: rules, row: row, p: p, src: src, client: client,
	}
	resp, detail, err := cs.send(ctx, req, body)
	if err == nil && resp.StatusCode == http.StatusUnauthorized && canRefresh(p, row) {
		resp, detail, err = t.retry(ctx, req, body, resp, cs)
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

// refreshOutcome is the event outcome of a use that failed to get a fresh
// credential: a denial (the connection needs reauthorization) or an error.
func refreshOutcome(err error) string {
	if errors.Is(err, ErrDenied) {
		return outcomeDenied
	}
	return outcomeError
}

// checkRequest applies the request rules that need no credential. internal
// says whether plain http is allowed. It returns the denial's event detail.
func checkRequest(req *http.Request, rules []HostRule, internal bool) (string, error) {
	if req.Method == http.MethodTrace || req.Method == http.MethodConnect {
		return denyMethod, ErrMethodNotAllowed
	}
	if err := checkTarget(req, rules, internal); err != nil {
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
func checkTarget(req *http.Request, rules []HostRule, internal bool) error {
	switch req.URL.Scheme {
	case "https":
	case "http":
		if !internal {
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

// credSender sends requests with one source's credential applied, only to
// its provider's hosts. It makes no access check: its users do.
type credSender struct {
	s *Store
	// internal says whether plain http is allowed.
	internal bool
	rules    []HostRule
	// row is the connection; its ID keys the cached client-certificate
	// transport.
	row    connectionRow
	p      Provider
	src    Source
	client *http.Client
	// rt, if set, is the transport to send with, instead of one from
	// roundTripperFor.
	rt http.RoundTripper
}

// send applies the credential to a clone of req carrying body and sends it.
// On error it also returns the event detail to record, if any.
func (c credSender) send(
	ctx context.Context,
	req *http.Request,
	body []byte,
) (*http.Response, string, error) {
	out := req.Clone(ctx)
	out.Host = ""
	ours := setBody(out, body)
	if err := c.p.Authorizer.Authorize(out, c.src); err != nil {
		return nil, detailAuthorize, errors.New("credentials: provider authorize failed")
	}
	if ours != nil && out.Body == ours {
		// Authorize may have read the body: send it from the start.
		setBody(out, body)
	}
	if err := checkTarget(out, c.rules, c.internal); err != nil {
		return nil, denyHost, err
	}
	rt := c.rt
	if rt == nil {
		var err error
		if rt, err = c.s.roundTripperFor(c.row, c.p, c.src, c.client); err != nil {
			return nil, detailUpstream, err
		}
	}
	resp, err := rt.RoundTrip(out)
	if err != nil {
		return nil, detailUpstream, err
	}
	return resp, "", nil
}

// retry handles a 401 to the first attempt, sent by first: it refreshes the
// credential, and if that gave a new one, authorizes u again and sends once
// more. Otherwise it returns resp. A refresh still cooling down from a failed
// one is not tried (see Store.fresh), so 401s do not hammer the source.
//
// The first attempt reached the source with the credential, so a failure
// here returns an event detail: the use is recorded.
func (t *proxyTransport) retry(
	ctx context.Context,
	req *http.Request,
	body []byte,
	resp *http.Response,
	first credSender,
) (*http.Response, string, error) {
	closeFirst := func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
	}
	_, src2, err := t.s.freshWith(ctx, first.client, first.row, true)
	if err != nil {
		closeFirst()
		return nil, detailRetryRefresh, err
	}
	if sameCredential(first.src.Credential, src2.Credential) {
		return resp, "", nil
	}
	row2, err := t.s.usable(ctx, t.u, ActionProxy)
	closeFirst()
	if err != nil {
		return nil, detailRetryDenied, err
	}
	second := first
	second.row, second.src = row2, src2
	return second.send(ctx, req, body)
}

func canRefresh(p Provider, row connectionRow) bool {
	return p.Refresher != nil && row.ExpiresAt != nil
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
	// fingerprint identifies the credential and client secret the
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
	tc := p.TLS
	if tc == nil {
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
	rt, err := tlsTransport(tc, src, base)
	if err != nil || rt == base {
		return rt, err
	}
	if cached {
		closeIdle(old.rt)
	}
	s.tlsTransports[key] = tlsEntry{fingerprint: fp, rt: rt}
	return rt, nil
}

// tlsTransport is base, or a clone of it presenting the client certificate
// tc supplies for src, if any. The clone is not cached.
func tlsTransport(
	tc TLSConfigurer,
	src Source,
	base http.RoundTripper,
) (http.RoundTripper, error) {
	cfg, err := tc.TLSConfig(src)
	if err != nil {
		return nil, errors.New("credentials: provider TLS config failed")
	}
	if cfg == nil || (len(cfg.Certificates) == 0 && cfg.GetClientCertificate == nil) {
		return base, nil
	}
	return clientCertTransport(base, cfg)
}

// tlsFingerprint digests what a provider's TLS config may derive from: the
// sealed credential and the client's secrets, in key order, each key and
// value length-prefixed. It is kept in memory only.
func tlsFingerprint(row connectionRow, src Source) [sha256.Size]byte {
	h := sha256.New()
	writeField(h, row.CredentialEnc)
	for _, k := range slices.Sorted(maps.Keys(src.Client.Secrets)) {
		writeField(h, k)
		writeField(h, src.Client.Secrets[k])
	}
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out
}

// writeField writes v to h prefixed with its length, so fields cannot run
// into one another.
func writeField(h hash.Hash, v string) {
	_ = binary.Write(h, binary.BigEndian, uint64(len(v)))
	_, _ = io.WriteString(h, v)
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
	row, err := s.usable(ctx, u, ActionToken)
	if err != nil {
		return Token{}, err
	}
	ev := Event{
		Org: u.Org, Connection: u.Connection, Consumer: u.Consumer, Actor: u.Actor,
		Action: string(ActionToken),
	}
	p, src, err := s.freshWith(ctx, s.clientFor(u.Consumer), row, false)
	if err != nil {
		ev.Outcome, ev.Detail = refreshOutcome(err), detailRefresh
		s.record(ctx, ev)
		return Token{}, err
	}
	te := p.Exporter
	if te == nil {
		ev.Outcome, ev.Detail = outcomeDenied, denyNotSupported
		s.record(ctx, ev)
		return Token{}, ErrNotSupported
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
	row, err := s.usable(ctx, u, ActionVerify)
	if err != nil {
		return err
	}
	ev := Event{
		Org: u.Org, Connection: u.Connection, Consumer: u.Consumer, Actor: u.Actor,
		Action: string(ActionVerify),
	}
	p, src, err := s.loadSource(ctx, row)
	if err != nil {
		ev.Outcome, ev.Detail = outcomeError, detailLoad
		s.record(ctx, ev)
		return err
	}
	wv := p.Verifier
	if wv == nil {
		ev.Outcome, ev.Detail = outcomeDenied, denyNotSupported
		s.record(ctx, ev)
		return ErrNotSupported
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

// ownerTransport sends requests with a credential not yet stored, for the
// provider's ConnectHook: as a consumer's transport does, only to the
// provider's hosts, never following redirects, but with no authorization check.
type ownerTransport struct{ cs credSender }

func (t ownerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	if _, err := checkRequest(req, t.cs.rules, t.cs.internal); err != nil {
		return nil, err
	}
	body, err := readBody(req)
	if err != nil {
		return nil, err
	}
	resp, _, err := t.cs.send(req.Context(), req, body)
	if err != nil {
		return nil, err
	}
	resp.Header.Del("Set-Cookie")
	resp.Request = req
	return resp, nil
}

// hookClient returns a client that applies src's credential on rules' hosts,
// for p's ConnectHook on a connection owned by member, and a func releasing
// its connections. It uses the owner's client (ownerClient).
func (s *Store) hookClient(
	p Provider,
	member syntax.DID,
	src Source,
	rules []HostRule,
) (*http.Client, func(), error) {
	client := s.ownerClient(member)
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	rt := base
	if tc := p.TLS; tc != nil {
		var err error
		if rt, err = tlsTransport(tc, src, base); err != nil {
			return nil, nil, err
		}
	}
	release := func() {
		if rt != base {
			closeIdle(rt)
		}
	}
	cs := credSender{
		s: s, internal: member != "", rules: rules, p: p, src: src, client: client, rt: rt,
	}
	return &http.Client{
		Transport: ownerTransport{cs: cs},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: client.Timeout,
	}, release, nil
}
