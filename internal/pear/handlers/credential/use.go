package credential

import (
	"bytes"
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
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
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
// missing, not active, or not granted to the app for the action.
const errUnavailable = "ConnectionUnavailable"

// groupUse authenticates an app acting as a group through the group's OAuth
// session, checks the session may call method, and names the use of
// connection it asks for. It answers failures on w.
func groupUse(
	s *services.Services, w http.ResponseWriter, r *http.Request,
	method syntax.NSID, connection string,
) (credentials.Use, bool) {
	ctx := r.Context()
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return credentials.Use{}, false
	}
	session, ok := caller.AsGroupSession()
	if !ok || session.ClientID == "" {
		httpx.WriteUnauthorized(ctx, w, "only an app acting as a group uses its connections", nil)
		return credentials.Use{}, false
	}
	if !handlers.RequireGroupMethod(w, r, caller, session.Group, method) {
		return credentials.Use{}, false
	}
	if connection == "" {
		httpx.WriteInvalidRequest(ctx, w, "connection is required", nil)
		return credentials.Use{}, false
	}
	return credentials.Use{
		Org:        session.Group,
		Connection: credentials.ConnectionID(connection),
		Consumer:   credentials.ConsumerID(session.ClientID),
		Actor:      session.Authorizer,
	}, true
}

// writeUseError answers a refused or failed use.
func writeUseError(w http.ResponseWriter, r *http.Request, what string, err error) {
	ctx := r.Context()
	switch {
	case errors.Is(err, credentials.ErrDenied), errors.Is(err, credentials.ErrNotFound),
		errors.Is(err, credentials.ErrReauthRequired):
		httpx.WriteError(ctx, w, errUnavailable, err.Error(), http.StatusBadRequest)
	case errors.Is(err, credentials.ErrHostNotAllowed),
		errors.Is(err, credentials.ErrHeaderNotAllowed),
		errors.Is(err, credentials.ErrMethodNotAllowed):
		httpx.WriteInvalidRequest(ctx, w, what, err)
	default:
		httpx.WriteError(ctx, w, "UpstreamFailure", fmt.Sprintf("%s: %v", what, err), http.StatusBadGateway)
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
	use, ok := groupUse(s, w, r, "network.habitat.credential.proxy", input.Connection)
	if !ok {
		return
	}
	if !strings.HasPrefix(input.Path, "/") || strings.HasPrefix(input.Path, "//") {
		httpx.WriteInvalidRequest(ctx, w, "path must start with a single /", nil)
		return
	}
	hosts, err := s.Credentials.ConnectionHosts(ctx, use.Org, use.Connection)
	if err != nil {
		writeUseError(w, r, "proxy", err)
		return
	}
	// The provider's single host. A provider with several hosts, or a
	// pattern, would need the app to name the host; none does yet.
	if len(hosts) != 1 || strings.Contains(string(hosts[0]), "*") {
		httpx.WriteNotSupported(ctx, w, "the connection's provider has no single host to proxy to")
		return
	}
	host := string(hosts[0])
	transport, err := s.Credentials.Transport(ctx, use)
	if err != nil {
		writeUseError(w, r, "proxy", err)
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
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(resp.Body, maxResponseBody+1)); err != nil {
		writeUseError(w, r, "proxy: reading the source's response", err)
		return
	}
	if buf.Len() > maxResponseBody {
		httpx.WriteError(ctx, w, "UpstreamFailure", "the source's response is too large", http.StatusBadGateway)
		return
	}
	out := habitat.NetworkHabitatCredentialProxyOutput{
		Status:  int64(resp.StatusCode),
		Body:    buf.String(),
		Headers: []habitat.NetworkHabitatCredentialDefsHeader{},
	}
	for name, values := range resp.Header {
		if droppedResponseHeaders[http.CanonicalHeaderKey(name)] {
			continue
		}
		for _, v := range values {
			out.Headers = append(out.Headers, habitat.NetworkHabitatCredentialDefsHeader{Name: name, Value: v})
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
	use, ok := groupUse(s, w, r, "network.habitat.credential.verifyWebhook", input.Connection)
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
		httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatCredentialVerifyWebhookOutput{Valid: true})
	case errors.Is(err, credentials.ErrInvalidSignature):
		httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatCredentialVerifyWebhookOutput{Valid: false})
	default:
		writeUseError(w, r, "verify webhook", err)
	}
}
