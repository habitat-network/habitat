package credential

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/scope"
)

// maxResponseBody caps a proxied response, which is returned whole as text.
const maxResponseBody = 5 << 20

// maxProxyInput caps what an app sends to proxy: queries and small writes, as
// apps read sources rather than upload to them.
const maxProxyInput = 5 << 20

// maxWebhookBody is the largest webhook a source sends: GitHub's are up to
// 25 MB (https://docs.github.com/en/webhooks/webhook-events-and-payloads).
const maxWebhookBody = 25 << 20

// maxVerifyInput caps what an app sends to verifyWebhook. A webhook is a string
// in it, in which each quote, backslash and line end of the webhook's own JSON
// takes two bytes. The rest is for the headers.
const maxVerifyInput = 2*maxWebhookBody + 1<<20

// droppedResponseHeaders are never passed back to the app.
var droppedResponseHeaders = map[string]bool{
	"Set-Cookie":        true,
	"Content-Length":    true,
	"Transfer-Encoding": true,
	"Connection":        true,
}

// errUnavailable is the answer to any use pear refused: the connection is
// missing or not active, or the session's credential scopes and its
// authorizer's current roles do not both allow the action on it.
const errUnavailable = "ConnectionUnavailable"

// errNotAuthorized is the answer when the session may use none of the
// provider's connections, whatever their state: see
// credentials.ErrNotAuthorized.
const errNotAuthorized = "NotAuthorized"

// useActions are the actions an app may hold on a connection, in the order
// listUsable names them.
var useActions = []credentials.Action{
	credentials.ActionProxy, credentials.ActionToken, credentials.ActionVerify,
}

// sessionPermit lets an app's org session use what both its token's
// credential scopes and its authorizer's current roles allow, asked again on
// every use.
type sessionPermit struct {
	s       *services.Services
	session authn.GroupSession
}

func (p sessionPermit) Allows(
	ctx context.Context, provider credentials.ProviderID, connection credentials.ConnectionID,
	action credentials.Action,
) (bool, error) {
	held, err := p.held(ctx)
	if err != nil {
		return false, err
	}
	if !held.GrantsCredential(string(provider), scope.CredentialAction(action)) {
		return false, credentials.ErrNotAuthorized
	}
	return held.AllowsCredential(
		string(provider),
		string(connection),
		scope.CredentialAction(action),
	), nil
}

// HoldsAny implements [credentials.Permit].
func (p sessionPermit) HoldsAny(ctx context.Context, action credentials.Action) (bool, error) {
	held, err := p.held(ctx)
	if err != nil {
		return false, err
	}
	return held.HoldsCredential(scope.CredentialAction(action)), nil
}

// held is what the session may do right now, group-wide.
func (p sessionPermit) held(ctx context.Context) (scope.Set, error) {
	return p.s.Groups.SessionPermissions(
		ctx, p.session.Group, p.session.Authorizer, p.session.Scopes, "")
}

// orgSession authenticates an app acting as a group through the group's
// OAuth session. It answers failures on w.
func orgSession(
	s *services.Services,
	w http.ResponseWriter,
	r *http.Request,
) (authn.GroupSession, bool) {
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return authn.GroupSession{}, false
	}
	session, ok := caller.AsGroupSession()
	if !ok || session.ClientID == "" {
		httpx.WriteUnauthorized(
			r.Context(),
			w,
			"only an app acting as a group uses its connections",
			nil,
		)
		return authn.GroupSession{}, false
	}
	return session, true
}

// readInput decodes r's JSON body, of at most limit bytes, into input. It
// answers failures on w. Callers authenticate first, so that only they can
// make pear hold a body.
func readInput(w http.ResponseWriter, r *http.Request, limit int64, input any) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(input)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeTooLarge(w, r)
		return false
	case err != nil:
		httpx.WriteInvalidRequest(r.Context(), w, "reading request body", err)
		return false
	}
	return true
}

func writeTooLarge(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(r.Context(), w, "PayloadTooLarge",
		"the request body is too large", http.StatusRequestEntityTooLarge)
}

// groupUse names the use of connection that session asks for, authorized by
// the session's scopes and its authorizer's roles. It answers failures on w.
// No rpc: scope is needed: the credential: scope is the permission.
func groupUse(
	s *services.Services, w http.ResponseWriter, r *http.Request,
	session authn.GroupSession, connection string,
) (credentials.Use, bool) {
	if connection == "" {
		httpx.WriteInvalidRequest(r.Context(), w, "connection is required", nil)
		return credentials.Use{}, false
	}
	return credentials.Use{
		Org:        session.Group,
		Connection: credentials.ConnectionID(connection),
		Consumer:   credentials.ConsumerID(session.ClientID),
		Actor:      session.Authorizer,
		Permit:     sessionPermit{s: s, session: session},
	}, true
}

// ListUsable implements network.habitat.credential.listUsable: the
// group's active connections the calling session may use, each with the
// actions it may take and the provider supports, then the member connections
// members shared with the group's connectors that the session may proxy
// through, each with its member. Asked for one provider's, it refuses a
// session that may proxy through none of them, so that a caller can tell that
// from no connections.
func ListUsable(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	session, ok := orgSession(s, w, r)
	if !ok {
		return
	}
	held, err := sessionPermit{s: s, session: session}.held(ctx)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("session permissions: %w", err))
		return
	}
	asked := credentials.ProviderID(r.URL.Query().Get("provider"))
	if asked != "" && (!s.Credentials.Supports(asked, credentials.ActionProxy) ||
		!held.GrantsCredential(string(asked), scope.CredentialProxy)) {
		httpx.WriteError(ctx, w, errNotAuthorized,
			"the session may use no connection of "+string(asked), http.StatusForbidden)
		return
	}
	conns, err := s.Credentials.ListConnections(ctx, session.Group, "")
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list connections: %w", err))
		return
	}
	out := habitat.NetworkHabitatCredentialListUsableOutput{
		Connections: []habitat.NetworkHabitatCredentialDefsConnection{},
	}
	for _, c := range conns {
		if asked != "" && c.Provider != asked {
			continue
		}
		var actions []string
		for _, a := range useActions {
			if s.Credentials.Supports(c.Provider, a) &&
				held.AllowsCredential(string(c.Provider), string(c.ID), scope.CredentialAction(a)) {
				actions = append(actions, string(a))
			}
		}
		if len(actions) == 0 {
			continue
		}
		out.Connections = append(out.Connections, usable(s.Credentials, c, actions))
	}
	shared, err := s.Credentials.ListSharedConnections(ctx, session.Group)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list shared connections: %w", err))
		return
	}
	for _, c := range shared {
		if asked != "" && c.Provider != asked {
			continue
		}
		// A shared connection is only ever proxied through.
		if s.Credentials.Supports(c.Provider, credentials.ActionProxy) &&
			held.AllowsCredential(string(c.Provider), string(c.ID), scope.CredentialProxy) {
			out.Connections = append(out.Connections,
				usable(s.Credentials, c, []string{string(credentials.ActionProxy)}))
		}
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, out)
}

// usable is how listUsable shows c, with the actions the session may take,
// with how the app routes the source's webhooks to it.
func usable(
	store *credentials.Store,
	c credentials.Connection,
	actions []string,
) habitat.NetworkHabitatCredentialDefsConnection {
	account, habitatApp := store.WebhookRoute(c)
	return habitat.NetworkHabitatCredentialDefsConnection{
		Id: string(c.ID), Provider: string(c.Provider), Name: c.Name,
		Member: string(c.Member), Account: c.Account,
		WebhookAccount: string(account), HabitatApp: habitatApp,
		Status: string(c.Status), Actions: actions,
	}
}

// writeUseError answers a refused or failed use.
func writeUseError(w http.ResponseWriter, r *http.Request, what string, err error) {
	ctx := r.Context()
	switch {
	// Before ErrDenied, which it wraps.
	case errors.Is(err, credentials.ErrNotAuthorized):
		httpx.WriteError(ctx, w, errNotAuthorized, err.Error(), http.StatusForbidden)
	case errors.Is(err, credentials.ErrDenied), errors.Is(err, credentials.ErrNotFound),
		errors.Is(err, credentials.ErrReauthRequired):
		httpx.WriteError(ctx, w, errUnavailable, err.Error(), http.StatusBadRequest)
	case errors.Is(err, credentials.ErrHostNotAllowed),
		errors.Is(err, credentials.ErrHeaderNotAllowed),
		errors.Is(err, credentials.ErrMethodNotAllowed):
		httpx.WriteInvalidRequest(ctx, w, what, err)
	default:
		httpx.WriteError(
			ctx,
			w,
			"UpstreamFailure",
			fmt.Sprintf("%s: %v", what, err),
			http.StatusBadGateway,
		)
	}
}

// Proxy implements network.habitat.credential.proxy.
func Proxy(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	session, ok := orgSession(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialProxyInput
	if !readInput(w, r, maxProxyInput, &input) {
		return
	}
	use, ok := groupUse(s, w, r, session, input.Connection)
	if !ok {
		return
	}
	if !strings.HasPrefix(input.Path, "/") || strings.HasPrefix(input.Path, "//") {
		httpx.WriteInvalidRequest(ctx, w, "path must start with a single /", nil)
		return
	}
	if input.ResponseEncoding != "" && input.ResponseEncoding != "text" &&
		input.ResponseEncoding != "base64" {
		httpx.WriteInvalidRequest(ctx, w, "responseEncoding must be text or base64", nil)
		return
	}
	// Before anything is told of the connection, as this authorizes the use.
	transport, err := s.Credentials.Transport(ctx, use)
	if err != nil {
		writeUseError(w, r, "proxy", err)
		return
	}
	hosts, err := s.Credentials.ConnectionHosts(ctx, use.Org, use.Connection)
	if err != nil {
		writeUseError(w, r, "proxy", err)
		return
	}
	host, ok := proxyHost(hosts, input.Host)
	if !ok {
		httpx.WriteInvalidRequest(ctx, w,
			"host is not one of the connection's hosts, or none was named", nil)
		return
	}
	var body io.Reader
	if input.Body != "" {
		body = strings.NewReader(input.Body)
	}
	req, err := http.NewRequestWithContext(ctx, input.Method, "https://"+host+input.Path, body)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "proxy request", err)
		return
	}
	for _, h := range input.Headers {
		req.Header.Add(h.Name, h.Value)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		writeUseError(w, r, "proxy", err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(resp.Body, maxResponseBody+1)); err != nil {
		writeUseError(w, r, "proxy: reading the source's response", err)
		return
	}
	if buf.Len() > maxResponseBody {
		httpx.WriteError(
			ctx,
			w,
			"UpstreamFailure",
			"the source's response is too large",
			http.StatusBadGateway,
		)
		return
	}
	payload, encoding := buf.String(), "text"
	if input.ResponseEncoding == "base64" {
		payload, encoding = base64.StdEncoding.EncodeToString(buf.Bytes()), "base64"
	}
	out := habitat.NetworkHabitatCredentialProxyOutput{
		Status:   int64(resp.StatusCode),
		Body:     payload,
		Encoding: encoding,
		Headers:  []habitat.NetworkHabitatCredentialDefsHeader{},
	}
	for name, values := range resp.Header {
		if droppedResponseHeaders[http.CanonicalHeaderKey(name)] {
			continue
		}
		for _, v := range values {
			out.Headers = append(
				out.Headers,
				habitat.NetworkHabitatCredentialDefsHeader{Name: name, Value: v},
			)
		}
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, out)
}

// VerifyWebhook implements network.habitat.credential.verifyWebhook.
func VerifyWebhook(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	session, ok := orgSession(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialVerifyWebhookInput
	if !readInput(w, r, maxVerifyInput, &input) {
		return
	}
	if len(input.Body) > maxWebhookBody {
		writeTooLarge(w, r)
		return
	}
	use, ok := groupUse(s, w, r, session, input.Connection)
	if !ok {
		return
	}
	headers := http.Header{}
	for _, h := range input.Headers {
		headers.Add(h.Name, h.Value)
	}
	err := s.Credentials.VerifyWebhook(ctx, use, []byte(input.Body), headers)
	switch {
	case err == nil:
		httpx.WriteJSON(
			ctx,
			w,
			http.StatusOK,
			habitat.NetworkHabitatCredentialVerifyWebhookOutput{Valid: true},
		)
	case errors.Is(err, credentials.ErrInvalidSignature):
		httpx.WriteJSON(
			ctx,
			w,
			http.StatusOK,
			habitat.NetworkHabitatCredentialVerifyWebhookOutput{Valid: false},
		)
	default:
		writeUseError(w, r, "verify webhook", err)
	}
}

// proxyHost picks the host a proxied request goes to: asked, if it is one of
// hosts as written (a wildcard rule names no single host), else the
// provider's first host, its API, unless that is a wildcard.
func proxyHost(hosts []credentials.HostRule, asked string) (string, bool) {
	if asked == "" {
		if len(hosts) == 0 || strings.Contains(string(hosts[0]), "*") {
			return "", false
		}
		return string(hosts[0]), true
	}
	for _, h := range hosts {
		if string(h) == asked && !strings.Contains(asked, "*") {
			return asked, true
		}
	}
	return "", false
}
