package oauthserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/utils"
)

// Paths, relative to the origin, of the MCP-shaped endpoints. They match the
// interface MCP clients expect — RFC 7591 dynamic client registration, no PAR,
// and mandatory PKCE — but share the atproto endpoints' fosite.OAuth2Provider
// and storage, and one kind of token serves both (see Door). A client with a
// client-id metadata document is accepted here too, though the metadata
// advertises only registration.
const (
	MCPMetadataPath = "/.well-known/oauth-authorization-server/mcp"
	MCPRegisterPath = "/mcp/oauth/register"
	// MCPAuthorizePath is served by package authorize, for the browser.
	MCPAuthorizePath = "/mcp/oauth/authorize"
	MCPTokenPath     = "/mcp/oauth/token"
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

func writeMCPOAuthError(ctx context.Context, w http.ResponseWriter, code, description string) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusBadRequest,
		map[string]string{"error": code, "error_description": description},
	)
}
