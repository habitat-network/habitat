package helpers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// This file is pear's side of the MCP authorization spec
// (https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization)
// as an OAuth client of an org's MCP server: discovering the server's
// authorization server and registering with it. The authorization code flow
// itself is OAuth2.

// mcpClientName is the client_name pear registers with MCP servers'
// authorization servers, which they typically show on their consent screen.
const mcpClientName = "Habitat"

// ErrMCPOAuthDiscovery is wrapped by every failure to discover an MCP server's
// OAuth setup or to register with its authorization server.
var ErrMCPOAuthDiscovery = errors.New("can't set up oauth with this mcp server")

// mcpServerURLPattern is an absolute http or https URL with a host and no
// userinfo.
var mcpServerURLPattern = regexp.MustCompile(`^https?://[^/?#@\s]+(?:[/?#]\S*)?$`)

// MCPOAuthEndpoints is how pear talks OAuth to an MCP server's authorization
// server, as discovered when the server is added.
type MCPOAuthEndpoints struct {
	// Resource is the server's canonical resource identifier (RFC 8707),
	// sent with every authorization and token request.
	Resource string
	Issuer   string
	AuthURL  string
	TokenURL string
	// IssParameterSupported is whether the authorization server sends iss in
	// its authorization responses (RFC 9207).
	IssParameterSupported bool
	AuthStyle             oauth2.AuthStyle
	Scopes                []string
}

// MCPOAuthClient is pear's OAuth client at an MCP server's authorization
// server. Secret is empty for a public client.
type MCPOAuthClient struct {
	ID     string
	Secret string
}

// Config returns e as Client.Config params, scopes space-separated under
// "scopes". MCPOAuthEndpointsFrom
// is its inverse.
func (e MCPOAuthEndpoints) Config() credentials.Params {
	return credentials.Params{
		"resource":                e.Resource,
		"issuer":                  e.Issuer,
		"auth_url":                e.AuthURL,
		"token_url":               e.TokenURL,
		"iss_parameter_supported": strconv.FormatBool(e.IssParameterSupported),
		"auth_style":              strconv.Itoa(int(e.AuthStyle)),
		"scopes":                  strings.Join(e.Scopes, " "),
	}
}

// MCPOAuthEndpointsFrom reads the params Config wrote. It ignores keys it
// doesn't know, so other settings can be stored beside them.
func MCPOAuthEndpointsFrom(p credentials.Params) (MCPOAuthEndpoints, error) {
	e := MCPOAuthEndpoints{
		Resource: p["resource"],
		Issuer:   p["issuer"],
		AuthURL:  p["auth_url"],
		TokenURL: p["token_url"],
	}
	if scopes := strings.Fields(p["scopes"]); len(scopes) > 0 {
		e.Scopes = scopes
	}
	if v := p["iss_parameter_supported"]; v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return MCPOAuthEndpoints{}, fmt.Errorf(
				"mcp oauth config: iss_parameter_supported: %w",
				err,
			)
		}
		e.IssParameterSupported = b
	}
	if v := p["auth_style"]; v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return MCPOAuthEndpoints{}, fmt.Errorf("mcp oauth config: auth_style: %w", err)
		}
		e.AuthStyle = oauth2.AuthStyle(n)
	}
	return e, nil
}

// DiscoverMCPOAuth discovers serverURL's authorization server and registers
// pear with it as a client redirecting to redirectURL, unless preregistered is
// given. Every failure wraps ErrMCPOAuthDiscovery.
func DiscoverMCPOAuth(
	ctx context.Context,
	client *http.Client,
	serverURL, redirectURL string,
	preregistered *MCPOAuthClient,
) (MCPOAuthEndpoints, MCPOAuthClient, error) {
	// Callers validate serverURL already; checking it again here, right
	// before requesting it, lets static analysis (CodeQL's request-forgery
	// query) see that the admin-supplied URL is checked. What it can reach is
	// limited by client, which in pear only dials public addresses (see
	// httpx.NewPublicClient).
	if !mcpServerURLPattern.MatchString(serverURL) {
		return MCPOAuthEndpoints{}, MCPOAuthClient{}, fmt.Errorf(
			"%w: url must be an absolute http or https URL", ErrMCPOAuthDiscovery,
		)
	}
	challenges, err := probeChallenges(ctx, client, serverURL)
	if err != nil {
		return MCPOAuthEndpoints{}, MCPOAuthClient{}, fmt.Errorf(
			"%w: %w",
			ErrMCPOAuthDiscovery,
			err,
		)
	}
	prm := protectedResourceMetadata(ctx, client, challenges, serverURL)
	if len(prm.AuthorizationServers) == 0 {
		return MCPOAuthEndpoints{}, MCPOAuthClient{}, fmt.Errorf(
			"%w: protected resource metadata names no authorization server", ErrMCPOAuthDiscovery,
		)
	}
	issuer := prm.AuthorizationServers[0]
	asm, err := auth.GetAuthServerMetadata(ctx, issuer, client)
	if err != nil {
		return MCPOAuthEndpoints{}, MCPOAuthClient{}, fmt.Errorf(
			"%w: authorization server metadata: %w", ErrMCPOAuthDiscovery, err,
		)
	}
	if asm == nil {
		// Servers from before metadata discovery (MCP 2025-03-26) use these
		// default endpoints.
		asm = &oauthex.AuthServerMeta{
			Issuer:                issuer,
			AuthorizationEndpoint: issuer + "/authorize",
			TokenEndpoint:         issuer + "/token",
			RegistrationEndpoint:  issuer + "/register",
		}
	} else if !slices.Contains(asm.CodeChallengeMethodsSupported, "S256") {
		return MCPOAuthEndpoints{}, MCPOAuthClient{}, fmt.Errorf(
			"%w: authorization server doesn't support PKCE S256",
			ErrMCPOAuthDiscovery,
		)
	}

	ep := MCPOAuthEndpoints{
		Resource:              prm.Resource,
		Issuer:                asm.Issuer,
		AuthURL:               asm.AuthorizationEndpoint,
		TokenURL:              asm.TokenEndpoint,
		IssParameterSupported: asm.AuthorizationResponseIssParameterSupported,
		Scopes:                scopesFromChallenges(challenges),
	}
	if len(ep.Scopes) == 0 {
		ep.Scopes = prm.ScopesSupported
	}
	// pear stores refresh tokens, so asks for them where it's an explicit
	// scope (see MCP SEP-2207).
	if slices.Contains(asm.ScopesSupported, "offline_access") &&
		!slices.Contains(ep.Scopes, "offline_access") {
		ep.Scopes = append(ep.Scopes, "offline_access")
	}

	if preregistered != nil {
		ep.AuthStyle = tokenAuthStyle(asm.TokenEndpointAuthMethodsSupported)
		return ep, *preregistered, nil
	}
	if asm.RegistrationEndpoint == "" {
		return MCPOAuthEndpoints{}, MCPOAuthClient{}, fmt.Errorf(
			"%w: its authorization server doesn't support dynamic client registration, "+
				"so it needs a pre-registered client id",
			ErrMCPOAuthDiscovery,
		)
	}
	authMethod := tokenAuthMethod(asm.TokenEndpointAuthMethodsSupported)
	reg, err := oauthex.RegisterClient(
		ctx,
		asm.RegistrationEndpoint,
		&oauthex.ClientRegistrationMetadata{
			RedirectURIs:            []string{redirectURL},
			TokenEndpointAuthMethod: authMethod,
			GrantTypes:              []string{"authorization_code", "refresh_token"},
			ResponseTypes:           []string{"code"},
			ClientName:              mcpClientName,
			Scope:                   strings.Join(ep.Scopes, " "),
			ApplicationType:         "web",
		},
		client,
	)
	if err != nil {
		return MCPOAuthEndpoints{}, MCPOAuthClient{}, fmt.Errorf(
			"%w: register client: %w", ErrMCPOAuthDiscovery, err,
		)
	}
	if reg.TokenEndpointAuthMethod != "" {
		authMethod = reg.TokenEndpointAuthMethod
	}
	ep.AuthStyle = authMethodStyle(authMethod)
	return ep, MCPOAuthClient{ID: reg.ClientID, Secret: reg.ClientSecret}, nil
}

// probeChallenges makes an unauthenticated MCP initialize request to
// serverURL and returns the WWW-Authenticate challenges it answers with, if
// any. A server that answers without asking for auth yields none, and
// discovery falls back to the well-known metadata locations.
func probeChallenges(
	ctx context.Context,
	client *http.Client,
	serverURL string,
) ([]oauthex.Challenge, error) {
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
		`"protocolVersion":"2025-11-25","capabilities":{},` +
		`"clientInfo":{"name":"habitat-pear","version":"0.1.0"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, strings.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build probe request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reach mcp server: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusUnauthorized {
		return nil, nil
	}
	challenges, err := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if err != nil {
		return nil, fmt.Errorf("parse WWW-Authenticate: %w", err)
	}
	return challenges, nil
}

// protectedResourceMetadata finds serverURL's protected resource metadata
// (RFC 9728): at the URL its challenges name, or at its well-known locations.
// Servers without any are, per MCP 2025-03-26, their own authorization server.
func protectedResourceMetadata(
	ctx context.Context,
	client *http.Client,
	challenges []oauthex.Challenge,
	serverURL string,
) *oauthex.ProtectedResourceMetadata {
	for _, candidate := range protectedResourceMetadataURLs(challenges, serverURL) {
		prm, err := oauthex.GetProtectedResourceMetadata(
			ctx, candidate.url, candidate.resource, client,
		)
		if err == nil && prm != nil {
			return prm
		}
	}
	// Some servers publish one resource identifier for a family of URLs (see
	// lenientProtectedResourceMetadata).
	for _, candidate := range protectedResourceMetadataURLs(challenges, serverURL) {
		if prm := lenientProtectedResourceMetadata(
			ctx,
			client,
			candidate.url,
			serverURL,
		); prm != nil {
			return prm
		}
	}
	u, err := url.Parse(serverURL)
	if err != nil {
		return &oauthex.ProtectedResourceMetadata{Resource: serverURL}
	}
	u.Path, u.RawQuery, u.Fragment = "", "", ""
	return &oauthex.ProtectedResourceMetadata{
		Resource:             serverURL,
		AuthorizationServers: []string{u.String()},
	}
}

// lenientProtectedResourceMetadata fetches protected resource metadata like
// oauthex.GetProtectedResourceMetadata, but accepts a resource identifier that
// is a path prefix of serverURL on the same origin instead of requiring an
// exact match (RFC 9728 section 3.3). Grafana Cloud's per-stack MCP URL
// https://mcp.grafana.com/mcp/<stack> publishes the resource
// https://mcp.grafana.com/mcp, with the stack's own authorization server. The
// metadata must still be about the same server (same origin, enclosing path),
// so a server can't claim another host's resource, and the authorization
// server URLs must still be https (or loopback). The issuer check on the
// authorization server metadata is unaffected. Returns nil on any problem.
func lenientProtectedResourceMetadata(
	ctx context.Context,
	client *http.Client,
	metadataURL, serverURL string,
) *oauthex.ProtectedResourceMetadata {
	su, err := url.Parse(serverURL)
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadataURL, http.NoBody)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var prm oauthex.ProtectedResourceMetadata
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&prm); err != nil {
		return nil
	}
	ru, err := url.Parse(prm.Resource)
	if err != nil || ru.Scheme != su.Scheme || ru.Host != su.Host {
		return nil
	}
	prefix := strings.TrimRight(ru.Path, "/")
	if su.Path != prefix && !strings.HasPrefix(su.Path, prefix+"/") {
		return nil
	}
	for _, as := range prm.AuthorizationServers {
		au, err := url.Parse(as)
		if err != nil || (au.Scheme != "https" && !isLoopbackHost(au.Hostname())) {
			return nil
		}
	}
	return &prm
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type prmCandidate struct {
	url string
	// resource is the resource identifier the metadata at url must name.
	resource string
}

// protectedResourceMetadataURLs lists where serverURL's protected resource
// metadata may be, in the order the MCP spec says to try them.
func protectedResourceMetadataURLs(
	challenges []oauthex.Challenge,
	serverURL string,
) []prmCandidate {
	var out []prmCandidate
	for _, c := range challenges {
		if u := c.Params["resource_metadata"]; u != "" {
			out = append(out, prmCandidate{url: u, resource: serverURL})
			break
		}
	}
	ru, err := url.Parse(serverURL)
	if err != nil {
		return out
	}
	mu := *ru
	mu.RawQuery, mu.Fragment = "", ""
	mu.Path = "/.well-known/oauth-protected-resource/" + strings.TrimLeft(ru.Path, "/")
	out = append(out, prmCandidate{url: mu.String(), resource: serverURL})
	mu.Path = "/.well-known/oauth-protected-resource"
	root := *ru
	root.Path, root.RawQuery, root.Fragment = "", "", ""
	out = append(out, prmCandidate{url: mu.String(), resource: root.String()})
	return out
}

func scopesFromChallenges(challenges []oauthex.Challenge) []string {
	for _, c := range challenges {
		if c.Scheme == "bearer" && c.Params["scope"] != "" {
			return strings.Fields(c.Params["scope"])
		}
	}
	return nil
}

// tokenAuthMethod picks how pear authenticates to a token endpoint supporting
// methods: with a client secret where it can, since pear can keep one, else
// as a public client.
func tokenAuthMethod(methods []string) string {
	for _, m := range []string{"client_secret_post", "client_secret_basic"} {
		if slices.Contains(methods, m) {
			return m
		}
	}
	if len(methods) == 0 {
		// RFC 8414's default when the metadata lists none.
		return "client_secret_basic"
	}
	return "none"
}

func tokenAuthStyle(methods []string) oauth2.AuthStyle {
	return authMethodStyle(tokenAuthMethod(methods))
}

func authMethodStyle(method string) oauth2.AuthStyle {
	switch method {
	case "client_secret_post", "none":
		return oauth2.AuthStyleInParams
	case "client_secret_basic":
		return oauth2.AuthStyleInHeader
	default:
		return oauth2.AuthStyleAutoDetect
	}
}
