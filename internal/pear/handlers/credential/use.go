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

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/scope"
)

// maxResponseBody caps a proxied response, which is returned whole as text.
const maxResponseBody = 5 << 20

// droppedResponseHeaders are never passed back to the app.
var droppedResponseHeaders = map[string]bool{
	"Set-Cookie":        true,
	"Content-Length":    true,
	"Transfer-Encoding": true,
	"Connection":        true,
}

// errUnavailable is the answer to any use pear refused: the connection is
// missing or not active, or the app's token and its live access do not both
// allow the action on it.
const errUnavailable = "ConnectionUnavailable"

// errNotAuthorized is the answer when the app may use none of the
// provider's connections, whatever their state: see
// credentials.ErrNotAuthorized.
const errNotAuthorized = "NotAuthorized"

// useActions are the actions an app may hold on a connection, in the order
// listUsable names them.
var useActions = []credentials.Action{
	credentials.ActionProxy, credentials.ActionToken, credentials.ActionVerify,
}

// actingApp is an app acting as a group, which uses the group's connections.
type actingApp struct {
	authn.GroupActor
	client groupactor.ClientID
	// member authorized the app's session. An installed app has none.
	member syntax.DID
	// installed is set for an app acting on its own. The connections members
	// share with the group's connectors are not for it: an admin approves the
	// connections it may use by name, and those come and go with the members.
	installed bool
}

// appPermit lets an app use what both its token's credential scopes and its
// live access allow, which for a session is its authorizer's current roles
// and for an installed app is what was approved. It is asked again on every
// use.
type appPermit struct {
	s   *services.Services
	app actingApp
}

func (p appPermit) Allows(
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
	if !held.AllowsCredential(
		string(provider),
		string(connection),
		scope.CredentialAction(action),
	) {
		return false, nil
	}
	if !p.app.installed {
		return true, nil
	}
	c, err := p.s.Credentials.GetConnection(ctx, p.app.Group, connection)
	if err != nil {
		return false, err
	}
	return c.Member == "", nil
}

// active reports whether the app may act for the group at all right now, which
// a paused or removed one may not.
func (a actingApp) active(ctx context.Context, s *services.Services) (bool, error) {
	active, err := s.Groups.ActsForGroup(ctx, a.Group, a.Actor)
	if err != nil {
		return false, fmt.Errorf("check installation: %w", err)
	}
	return active, nil
}

// held is what the app may do right now, group-wide.
func (p appPermit) held(ctx context.Context) (scope.Set, error) {
	return p.s.Groups.SessionPermissions(ctx, p.app.Group, p.app.Actor, p.app.Scopes, "")
}

// orgApp authenticates an app acting as a group, through the group's OAuth
// session or as installed there. It answers failures on w.
func orgApp(s *services.Services, w http.ResponseWriter, r *http.Request) (actingApp, bool) {
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return actingApp{}, false
	}
	acting, _ := caller.AsGroupActor()
	app := actingApp{GroupActor: acting}
	switch actor := acting.Actor.(type) {
	case groupactor.Member:
		app.client, app.member = actor.ClientID, actor.DID
	case groupactor.Installation:
		app.client, app.installed = actor.ClientID, true
	}
	if app.client == "" {
		httpx.WriteUnauthorized(
			r.Context(),
			w,
			"only an app acting as a group uses its connections",
			nil,
		)
		return actingApp{}, false
	}
	return app, true
}

// groupUse authenticates an app acting as a group and names the use of
// connection it asks for, authorized as [appPermit] says. It answers failures
// on w. No rpc: scope is needed: the credential: scope is the permission.
func groupUse(
	s *services.Services, w http.ResponseWriter, r *http.Request, connection string,
) (actingApp, credentials.Use, bool) {
	app, ok := orgApp(s, w, r)
	if !ok {
		return actingApp{}, credentials.Use{}, false
	}
	if connection == "" {
		httpx.WriteInvalidRequest(r.Context(), w, "connection is required", nil)
		return actingApp{}, credentials.Use{}, false
	}
	return app, credentials.Use{
		Org:        app.Group,
		Connection: credentials.ConnectionID(connection),
		Consumer:   credentials.ConsumerID(app.client),
		Actor:      app.member,
		Permit:     appPermit{s: s, app: app},
	}, true
}

// ListUsable implements network.habitat.credential.listUsable: the
// group's active connections the calling app may use, each with the actions it
// may take and the provider supports, then, for an app's session, the member
// connections members shared with the group's connectors that it may proxy
// through, each with its member. Asked for one provider's, it refuses an app
// that may proxy through none of them, so that a caller can tell that from no
// connections. An installed app that is paused or removed is refused too.
func ListUsable(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	app, ok := orgApp(s, w, r)
	if !ok {
		return
	}
	if app.installed {
		active, err := app.active(ctx, s)
		if err != nil {
			httpx.WriteServerError(ctx, w, err)
			return
		}
		if !active {
			writeInactive(w, r)
			return
		}
	}
	held, err := appPermit{s: s, app: app}.held(ctx)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("app permissions: %w", err))
		return
	}
	asked := credentials.ProviderID(r.URL.Query().Get("provider"))
	if asked != "" && (!s.Credentials.Supports(asked, credentials.ActionProxy) ||
		!held.GrantsCredential(string(asked), scope.CredentialProxy)) {
		httpx.WriteError(ctx, w, errNotAuthorized,
			"the app may use no connection of "+string(asked), http.StatusForbidden)
		return
	}
	conns, err := s.Credentials.ListConnections(ctx, app.Group, "")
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
	if app.installed {
		httpx.WriteJSON(ctx, w, http.StatusOK, out)
		return
	}
	shared, err := s.Credentials.ListSharedConnections(ctx, app.Group)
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

// usable is how listUsable shows c, with the actions the app may take,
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

// writeInactive answers an app whose installation may not act now.
func writeInactive(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(r.Context(), w, errNotAuthorized,
		"the app's installation is not active", http.StatusForbidden)
}

// writeAppUseError answers a refused or failed use by app. An installed app is
// told the same of a connection it may not use as of one that does not exist,
// so that it cannot confirm an ID it was not approved for: only the audit says
// which it was.
func writeAppUseError(
	s *services.Services, w http.ResponseWriter, r *http.Request,
	app actingApp, what string, err error,
) {
	if !app.installed ||
		!errors.Is(err, credentials.ErrDenied) && !errors.Is(err, credentials.ErrNotFound) {
		writeUseError(w, r, what, err)
		return
	}
	ctx := r.Context()
	active, err := app.active(ctx, s)
	switch {
	case err != nil:
		httpx.WriteServerError(ctx, w, err)
	case !active:
		writeInactive(w, r)
	default:
		httpx.WriteError(ctx, w, errUnavailable,
			"no active connection the app may use this way", http.StatusBadRequest)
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
	var input habitat.NetworkHabitatCredentialProxyInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	app, use, ok := groupUse(s, w, r, input.Connection)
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
	if app.installed {
		// Before the connection's hosts can shape the answer.
		if _, err := s.Credentials.Transport(ctx, use); err != nil {
			writeAppUseError(s, w, r, app, "proxy", err)
			return
		}
	}
	hosts, err := s.Credentials.ConnectionHosts(ctx, use.Org, use.Connection)
	if err != nil {
		writeAppUseError(s, w, r, app, "proxy", err)
		return
	}
	host, ok := proxyHost(hosts, input.Host)
	if !ok {
		httpx.WriteInvalidRequest(ctx, w,
			"host is not one of the connection's hosts, or none was named", nil)
		return
	}
	transport, err := s.Credentials.Transport(ctx, use)
	if err != nil {
		writeAppUseError(s, w, r, app, "proxy", err)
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
		writeAppUseError(s, w, r, app, "proxy", err)
		return
	}
	defer resp.Body.Close()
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
	var input habitat.NetworkHabitatCredentialVerifyWebhookInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	app, use, ok := groupUse(s, w, r, input.Connection)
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
		writeAppUseError(s, w, r, app, "verify webhook", err)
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
