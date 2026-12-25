package oauthserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ory/fosite"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/habitat-network/habitat/internal/webui"
)

// Paths, relative to the origin, of the MCP-shaped endpoints OAuthServer
// serves. They match the interface MCP clients expect — RFC 7591 dynamic
// client registration, no PAR, and mandatory PKCE — but share the atproto
// endpoints' fosite.OAuth2Provider, storage, sign-in (login.Router), and
// callback (callback): once the client is identified and the user is prompted
// for their handle (mcpAuthorize, mcpAuthorizeSubmit), the rest of the flow is
// the same pipeline atproto clients go through, and PDS/Google logins both
// endpoint sets initiate land back at the one /oauth-callback the login
// providers are registered with. See issuerFor and OAuthServer.ValidateRaw for
// how a single token type serves both. A client with a client-id metadata
// document is accepted here too, though the metadata advertises only
// registration.
const (
	MCPMetadataPath  = "/.well-known/oauth-authorization-server/mcp"
	MCPRegisterPath  = "/mcp/oauth/register"
	MCPAuthorizePath = "/mcp/oauth/authorize"
	// MCPAuthorizePagePath is the pear-pages page the browser is redirected to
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

	clientID := "mcp-" + utils.RandomNonce(24)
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
		// A browser takes the host of https:///evil.example from the path.
		if u.Hostname() == "" {
			return fmt.Errorf("https redirect uris must name a host: %q", raw)
		}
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

// mcpAuthorize validates the client's authorization request — PKCE and
// scope are enforced by the shared fosite config (see NewOAuthServer), only
// the "resource" parameter (RFC 8707) is MCP-specific — and redirects the
// browser to the pear-pages handle prompt (MCPAuthorizePagePath), binding the
// pending request to this browser as authorize does so the shared callback
// can pick it up once the user signs in. That page POSTs the entered handle
// back to mcpAuthorizeSubmit.
func (o *OAuthServer) mcpAuthorize(r *web.Request) *web.Response {
	ctx := r.Context()
	// There are no pushed requests here, and fosite would mix one with the
	// parameters of this one.
	if r.FormValue("request_uri") != "" {
		return o.authorizeError(ctx, nil, fosite.ErrInvalidRequest.WithHint(
			"The 'request_uri' parameter is not supported.",
		))
	}
	ar, err := o.provider.NewAuthorizeRequest(ctx, r.Request)
	if err != nil {
		return o.authorizeError(ctx, ar, err)
	}
	// A client named by its document's URL must follow atproto's rules here
	// too, until MCP metadata documents get a rule of their own (stage 5 of the
	// OAuth refactor design).
	if stop := refuseInvalidClient(ctx, ar.GetClient()); stop != nil {
		return stop
	}
	if err := o.checkCredentialScopes(ar.GetRequestedScopes()); err != nil {
		return o.authorizeError(ctx, ar, err)
	}
	var audience fosite.Arguments
	if resource := r.Form.Get("resource"); resource != "" {
		canonical, ok := o.canonicalResource(ctx, resource)
		if !ok {
			return o.authorizeError(ctx, ar, fosite.ErrInvalidRequest.WithHint(
				"The 'resource' parameter does not identify this MCP server.",
			))
		}
		audience = fosite.Arguments{canonical}
	}
	// Set even when empty, to replace what fosite read from its own audience
	// parameter, which isn't checked as resource is.
	ar.SetRequestedAudience(audience)
	// fosite only validates PKCE when generating the authorize *response*
	// (finishAuthorize, after the user signs in), which is too late to tell an
	// MCP client its request was malformed. Check it eagerly here instead.
	if r.Form.Get("code_challenge") == "" || r.Form.Get("code_challenge_method") != "S256" {
		return o.authorizeError(ctx, ar, fosite.ErrInvalidRequest.WithHint(
			"PKCE with the S256 code challenge method is required.",
		))
	}
	ar.SetSession(newSession())
	requestKey := utils.RandomNonce(24)
	if err := o.storage.CreatePARSession(ctx, requestKey, ar); err != nil {
		return web.Abortf(http.StatusInternalServerError, "save request: %w", err)
	}
	if err := o.flows.bind(ctx, requestKey, signin.Browser(r)); err != nil {
		return web.Abortf(http.StatusInternalServerError, "bind request: %w", err)
	}
	// The stored request keeps no login_hint, so the page's prefill is saved
	// alongside it.
	loginHint := r.Form.Get("login_hint")
	remembered, ok := o.signin.Remembered(r.Request)
	if loginHint == "" && ok && !asksForAccount(ar) {
		// Prefill the prompt with whoever last signed in through pear.
		loginHint = remembered.Display()
	}
	if err := o.flows.saveHint(
		ctx, requestKey, signin.Browser(r), signInHint{Display: loginHint},
	); err != nil {
		return web.Abortf(http.StatusInternalServerError, "save hint: %w", err)
	}
	return webui.SeeOther(pagePath(MCPAuthorizePagePath, requestKey))
}

// mcpAuthorizeSubmit resolves the handle submitted from
// MCPAuthorizePagePath to a DID and starts that DID's sign-in through
// o.loginRouter — the same routing authorize uses, so an MCP client
// signs a user in exactly the way the org they belong to requires (PDS,
// Google, or password). The pending request is the one the form's request
// field names; the provider's opaque flow state is saved in the flow store
// for the shared callback to pick up once the login completes.
func (o *OAuthServer) mcpAuthorizeSubmit(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[handleForm]()
	if err != nil {
		return web.Fail(err)
	}
	requestKey := form.Request
	if _, stop := o.pageRequest(r, requestKey); stop != nil {
		return stop
	}
	page := pagePath(MCPAuthorizePagePath, requestKey)
	handle := strings.TrimPrefix(strings.TrimSpace(form.Handle), "@")
	if handle == "" {
		return webui.FormError(page, "handle", "Enter your handle.")
	}
	did, err := o.signin.Resolve(ctx, handle)
	if err != nil || did == "" {
		return webui.FormError(page, "handle", msgMCPHandleFailed)
	}
	if err := o.storage.UpdatePARSessionSubject(ctx, requestKey, did); err != nil {
		return web.Abortf(
			http.StatusInternalServerError,
			"failed to update request subject: %w",
			err,
		)
	}

	redirect, state, providerStateKey, err := o.loginRouter.Authorize(ctx, did)
	if err != nil {
		return webui.FormError(page, "handle", msgMCPHandleFailed)
	}
	if err := o.flows.saveHop(ctx, state, signin.Browser(r), loginHop{
		RequestKey: requestKey, Subject: did, ProviderStateKey: providerStateKey,
	}); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save login: %w", err)
	}
	return inertia.Location(redirect)
}

// msgMCPHandleFailed is the MCP handle prompt's error for a handle pear can't
// sign in with.
const msgMCPHandleFailed = "Couldn't sign in with that handle. Check it and try again."

func writeMCPOAuthError(ctx context.Context, w http.ResponseWriter, code, description string) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusBadRequest,
		map[string]string{"error": code, "error_description": description},
	)
}
