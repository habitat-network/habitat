package oauthserver

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/usersession"
	"github.com/ory/fosite"
)

// scopeMCP is the only scope MCP clients normally request; it carries no
// meaning of its own to the shared ScopeStrategy.
const scopeMCP = "mcp"

// Paths, relative to the origin, of the MCP-shaped endpoints OAuthServer
// serves. They match the interface MCP clients expect — RFC 7591 dynamic
// client registration instead of client-id metadata documents, no PAR, and
// mandatory PKCE — but share the atproto endpoints' fosite.OAuth2Provider,
// storage, sign-in (login.Router), and callback (HandleCallback): once the
// client is identified and the user is prompted for their handle
// (HandleMCPAuthorize, HandleMCPAuthorizeSubmit), the rest of the flow is the
// same pipeline atproto clients go through, and PDS/Google logins both
// endpoint sets initiate land back at the one /oauth-callback the login
// providers are registered with. See issuerFor and OAuthServer.ValidateRaw
// for how a single token type serves both.
const (
	MCPMetadataPath  = "/.well-known/oauth-authorization-server/mcp"
	MCPRegisterPath  = "/mcp/oauth/register"
	MCPAuthorizePath = "/mcp/oauth/authorize"
	// MCPAuthorizePagePath is the pear-pages route the browser is redirected to
	// for the handle prompt; it POSTs the handle to MCPAuthorizeSubmitPath.
	MCPAuthorizePagePath   = "/ui/login/mcp"
	MCPAuthorizeSubmitPath = "/mcp/oauth/authorize/submit"
	MCPTokenPath           = "/mcp/oauth/token"
	// MCPIssuerPath and MCPResourcePath are the paths of the MCP issuer and
	// resource, relative to the origin.
	MCPIssuerPath   = "/mcp"
	MCPResourcePath = "/mcp"
)

// MCPIssuer returns the authorization server identifier MCP clients discover
// through RFC 8414 metadata (MCPMetadataPath).
func (o *OAuthServer) MCPIssuer() string { return o.issuer + MCPIssuerPath }

func (o *OAuthServer) mcpResource() string { return o.issuer + MCPResourcePath }

// mcpOrgResource is the canonical per-org MCP endpoint, and so the audience
// of a token issued to an MCP client for org.
func (o *OAuthServer) mcpOrgResource(org syntax.DID) string {
	return o.mcpResource() + "/" + org.String()
}

// errInvalidTarget is RFC 8707's error for a "resource" parameter that is
// missing, malformed, or names no resource this server serves.
var errInvalidTarget = &fosite.RFC6749Error{
	ErrorField:       "invalid_target",
	DescriptionField: "The requested resource is invalid, missing, unknown, or malformed.",
	CodeField:        http.StatusBadRequest,
}

// resolveMCPOrg resolves the org a "resource" parameter names, as
// <origin>/mcp/<org DID or handle>, to its DID. The bare MCP resource names no
// org and is refused, as is anything else.
func (o *OAuthServer) resolveMCPOrg(ctx context.Context, resource string) (syntax.DID, error) {
	rest, ok := strings.CutPrefix(resource, o.mcpResource()+"/")
	if !ok || rest == "" || strings.ContainsAny(rest, "/?#") {
		return "", errInvalidTarget.WithHint(
			"The 'resource' parameter must name an org's MCP endpoint, " +
				o.mcpResource() + "/<org handle or DID>.",
		)
	}
	atid, err := syntax.ParseAtIdentifier(rest)
	if err != nil {
		return "", errInvalidTarget.WithHintf("%q is not a handle or DID.", rest)
	}
	id, err := o.directory.Lookup(ctx, atid)
	if err != nil {
		return "", errInvalidTarget.WithHintf("Couldn't resolve the org %q.", rest).WithWrap(err)
	}
	return id.DID, nil
}

// mcpScopes are the scopes an MCP client is granted for org: mcp, read access
// to org's spaces (those org is the authority of), and the mcp_* scopes the
// user chose at consent (see chosenMCPScopes).
func mcpScopes(org syntax.DID, chosen []string) []string {
	return append(
		[]string{scopeMCP, "space:*?authority=" + org.String() + "&action=read"},
		chosen...,
	)
}

// anyMCPServerScopes grant every connected server's tools, resources and
// prompts.
func anyMCPServerScopes() []string {
	return []string{
		scope.MCPScope{Kind: scope.MCPTool, Server: scope.AnyMCPServer}.String(),
		scope.MCPScope{Kind: scope.MCPResources, Server: scope.AnyMCPServer}.String(),
		scope.MCPScope{Kind: scope.MCPPrompts, Server: scope.AnyMCPServer}.String(),
	}
}

// mcpOrgOf returns the org a token issued to an MCP client was granted for,
// from its audience.
func (o *OAuthServer) mcpOrgOf(audience []string) (syntax.DID, error) {
	for _, aud := range audience {
		if rest, ok := strings.CutPrefix(aud, o.mcpResource()+"/"); ok {
			return syntax.ParseDID(rest)
		}
	}
	return "", errors.New("no MCP org audience")
}

// HandleMCPMetadata serves RFC 8414 authorization server metadata for the MCP
// endpoints.
func (o *OAuthServer) HandleMCPMetadata(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(r.Context(), w, http.StatusOK, buildMCPAuthServerMetadata(o.issuer))
}

// mcpRegisterRequest is the RFC 7591 registration request. Fields this server
// doesn't act on are ignored.
type mcpRegisterRequest struct {
	RedirectURIs []string `json:"redirect_uris"`
	GrantTypes   []string `json:"grant_types"`
	ClientName   string   `json:"client_name"`
}

// HandleMCPRegister implements RFC 7591 dynamic client registration.
// Registered clients are always public and must use PKCE.
func (o *OAuthServer) HandleMCPRegister(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req mcpRegisterRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeMCPOAuthError(ctx, w, "invalid_client_metadata", "failed to decode request body")
		return
	}
	if len(req.RedirectURIs) == 0 {
		writeMCPOAuthError(ctx, w, "invalid_redirect_uri", "redirect_uris is required")
		return
	}
	for _, raw := range req.RedirectURIs {
		if err := validateRedirectURI(raw); err != nil {
			writeMCPOAuthError(ctx, w, "invalid_redirect_uri", err.Error())
			return
		}
	}
	grantTypes := req.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	}
	for _, g := range grantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			writeMCPOAuthError(ctx, w, "invalid_client_metadata", "unsupported grant type "+g)
			return
		}
	}

	clientID, err := randomToken(24)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("generate client id: %w", err))
		return
	}
	clientID = "mcp-" + clientID
	uris, _ := json.Marshal(req.RedirectURIs)
	grants, _ := json.Marshal(grantTypes)
	if err := o.storage.createRegisteredClient(ctx, &RegisteredClient{
		ClientID: clientID, ClientName: req.ClientName, RedirectURIs: uris, GrantTypes: grants,
	}); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("register client: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusCreated, map[string]any{
		"client_id":                  clientID,
		"client_id_issued_at":        time.Now().Unix(),
		"client_name":                req.ClientName,
		"redirect_uris":              req.RedirectURIs,
		"grant_types":                grantTypes,
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

// validateRedirectURI accepts https URIs, http loopback URIs, and private-use
// custom schemes used by native apps (RFC 8252), and rejects the rest.
func validateRedirectURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Fragment != "" {
		return fmt.Errorf("invalid redirect uri %q", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		switch u.Hostname() {
		case "localhost", "127.0.0.1", "::1":
			return nil
		}
		return fmt.Errorf("http redirect uris must be loopback: %q", raw)
	case "javascript", "data", "file", "ftp", "blob", "about":
		return fmt.Errorf("unsupported redirect uri scheme %q", u.Scheme)
	}
	return nil
}

// HandleMCPAuthorize validates the client's authorization request — PKCE and
// scope are enforced by the shared fosite config (see NewOAuthServer), only
// the "resource" parameter (RFC 8707) is MCP-specific: it is required, and
// must name an org's endpoint (see resolveMCPOrg) — and stores the pending
// request under the same request-key cookie HandleAuthorize uses so the
// shared HandleCallback can pick it up once the user signs in.
//
// When the browser's pear session may sign the request in (see
// mcpSessionAccount: the request names no account or the session's, and does
// not ask for the account prompt), it skips the handle prompt and the
// provider login and redirects straight to the consent page. Otherwise it
// redirects to the pear-pages handle prompt (MCPAuthorizePagePath), which
// POSTs the entered handle back to HandleMCPAuthorizeSubmit.
func (o *OAuthServer) HandleMCPAuthorize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	session, err := o.sessionStore.Get(r, sessionName)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to get cookie: %w", err))
		return
	}
	ar, err := o.provider.NewAuthorizeRequest(ctx, r)
	if err != nil {
		o.provider.WriteAuthorizeError(ctx, w, ar, err)
		return
	}
	// The client may ask for nothing but mcp: what it is granted is chosen at
	// consent (see finishAuthorize). Its registered scopes are wider only so a
	// grant is admitted again on refresh (see dynamicClient.GetScopes).
	for _, requested := range ar.GetRequestedScopes() {
		if requested != scopeMCP {
			o.provider.WriteAuthorizeError(ctx, w, ar, fosite.ErrInvalidScope.WithHintf(
				"The OAuth 2.0 Client is not allowed to request scope '%s'.", requested,
			))
			return
		}
	}
	org, err := o.resolveMCPOrg(ctx, r.Form.Get("resource"))
	if err != nil {
		o.provider.WriteAuthorizeError(ctx, w, ar, err)
		return
	}
	// The token is bound to the org through its audience, the org's canonical
	// endpoint; storing it as granted carries it through to finishAuthorize.
	ar.GrantAudience(o.mcpOrgResource(org))
	// fosite only validates PKCE when generating the authorize *response*
	// (finishAuthorize, after the user signs in), which is too late to tell an
	// MCP client its request was malformed. Check it eagerly here instead.
	if r.Form.Get("code_challenge") == "" || r.Form.Get("code_challenge_method") != "S256" {
		o.provider.WriteAuthorizeError(
			ctx,
			w,
			ar,
			fosite.ErrInvalidRequest.WithHint(
				"PKCE with the S256 code challenge method is required.",
			),
		)
		return
	}
	sess := newSession()
	ar.SetSession(sess)
	requestKey, err := randomToken(24)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("generate request id: %w", err))
		return
	}
	if err := o.storage.CreatePARSession(ctx, requestKey, ar); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("save request: %w", err))
		return
	}
	session.Values[requestKeyCookie] = requestKey
	if err := session.Save(r, w); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return
	}
	if did, ok := o.mcpSessionAccount(ctx, w, r, ar, sess, requestKey); ok {
		o.continueWithSession(ctx, w, r, session, requestKey, did)
		return
	}
	clientName := ""
	if c, ok := ar.GetClient().(clientDisplay); ok {
		clientName = c.displayName()
	}
	loginHint := r.Form.Get("login_hint")
	if remembered, ok := o.loginHint.read(r); loginHint == "" && ok && !asksForAccount(ar) {
		// Prefill the prompt with whoever last signed in through pear.
		loginHint = remembered.Handle
		if loginHint == "" {
			loginHint = remembered.DID.String()
		}
	}
	page := url.Values{
		"client_name": {clientName},
		"login_hint":  {loginHint},
	}
	http.Redirect(w, r, MCPAuthorizePagePath+"?"+page.Encode(), http.StatusSeeOther)
}

// mcpAuthorizeSubmitRequest is the JSON body the pear-pages handle prompt
// POSTs to HandleMCPAuthorizeSubmit.
type mcpAuthorizeSubmitRequest struct {
	Handle string `json:"handle"`
}

// HandleMCPAuthorizeSubmit resolves the handle submitted from
// MCPAuthorizePagePath to a DID and answers {"redirect": ...} with where the
// page sends the browser next. When the browser's pear session is for that
// account and may stand in for its login (see submittedSessionAccount), that
// is the consent page, with no provider login. Otherwise it starts that DID's
// sign-in through o.loginRouter — the same routing HandleAuthorize uses, so
// an MCP client signs a user in exactly the way the org they belong to
// requires (PDS, Google, or password) — and the redirect is the provider's.
// The pending request is found via the request-key cookie HandleMCPAuthorize
// set; the provider's opaque flow state is stashed back into that same cookie
// for the shared HandleCallback to pick up once the login completes. A
// request another origin's page sends is refused (see refuseCrossOrigin).
func (o *OAuthServer) HandleMCPAuthorizeSubmit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if o.refuseCrossOrigin(w, r) {
		return
	}
	session, err := o.sessionStore.Get(r, sessionName)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to get cookie: %w", err))
		return
	}
	requestKey := pendingRequestKey(session)
	if _, err := o.storage.GetPARSession(ctx, requestKey); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "unknown or expired authorization request", err)
		return
	}

	var req mcpAuthorizeSubmitRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid request body", err)
		return
	}
	handle := strings.TrimPrefix(strings.TrimSpace(req.Handle), "@")
	if handle == "" {
		httpx.WriteError(ctx, w, "InvalidRequest", "Enter your handle.", http.StatusBadRequest)
		return
	}
	did, err := o.resolveLoginHint(ctx, handle)
	if err != nil || did == "" {
		httpx.WriteError(
			ctx, w, "InvalidRequest", "Couldn't sign in with that handle. Check it and try again.",
			http.StatusBadRequest,
		)
		return
	}
	if err := o.storage.UpdatePARSessionSubject(ctx, requestKey, did); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to update request subject: %w", err))
		return
	}

	if o.submittedSessionAccount(ctx, w, r, requestKey, did) {
		if !o.saveLoginProof(ctx, w, r, session, requestKey, loginProof{
			RequestKey: requestKey,
			Subject:    did,
		}) {
			return
		}
		o.metrics.authorizeSuccess(ctx)
		httpx.WriteJSON(ctx, w, http.StatusOK, map[string]string{"redirect": consentPath})
		return
	}

	redirect, state, providerStateKey, err := o.loginRouter.Authorize(ctx, did)
	if err != nil {
		httpx.WriteError(
			ctx, w, "InvalidRequest", "Couldn't sign in with that handle. Check it and try again.",
			http.StatusBadRequest,
		)
		return
	}
	if err := saveLoginHop(session, state, loginHop{
		RequestKey: requestKey, Subject: did, ProviderStateKey: providerStateKey,
	}); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	if err := session.Save(r, w); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, map[string]string{"redirect": redirect})
}

// mcpSessionAccount returns the account of the browser's user session when
// it may sign in the MCP authorization request ar, stored under requestKey
// with session sess, without the handle prompt: the request names no account
// in its login_hint or names the session's, and sessionFor accepts the
// session. The request's stored subject is then set to that account. ok is
// false in every other case, including any failure, and the request takes
// the handle prompt as it would without a session.
func (o *OAuthServer) mcpSessionAccount(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	ar fosite.AuthorizeRequester,
	sess *session,
	requestKey string,
) (did syntax.DID, ok bool) {
	// Without a session to use, don't resolve the hint: that is a lookup,
	// and for a work email may provision an identity.
	if _, err := r.Cookie(usersession.CookieName); err != nil || asksForAccount(ar) {
		return "", false
	}
	var hinted syntax.DID
	if hint := r.Form.Get("login_hint"); hint != "" {
		resolved, err := o.resolveLoginHint(ctx, hint)
		if err != nil || resolved == "" {
			return "", false
		}
		hinted = resolved
		// Only in memory, so that sessionFor leaves a session for another
		// account alone; the stored request is set once an account is chosen.
		sess.SetSubject(hinted.String())
	}
	did, ok = o.sessionFor(ctx, w, r, ar, o.loginRouter.SignedIn)
	if !ok || (hinted != "" && did != hinted) {
		return "", false
	}
	if err := o.storage.UpdatePARSessionSubject(ctx, requestKey, did); err != nil {
		slog.WarnContext(ctx, "failed to set request subject from session", "err", err)
		return "", false
	}
	return did, true
}

// submittedSessionAccount reports whether the browser's user session may
// stand in for the provider login of did, the account submitted at the handle
// prompt for the request requestKey names, whose stored subject is already
// did. It is false in every other case, including any failure.
func (o *OAuthServer) submittedSessionAccount(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	requestKey string,
	did syntax.DID,
) bool {
	requester, err := o.storage.GetPARSession(ctx, requestKey)
	if err != nil {
		slog.WarnContext(ctx, "failed to get request", "err", err)
		return false
	}
	if requester.GetSession().GetSubject() != did.String() {
		return false
	}
	sessionDID, ok := o.sessionFor(ctx, w, r, requester, o.loginRouter.SignedIn)
	return ok && sessionDID == did
}

func writeMCPOAuthError(ctx context.Context, w http.ResponseWriter, code, description string) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusBadRequest,
		map[string]string{"error": code, "error_description": description},
	)
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
