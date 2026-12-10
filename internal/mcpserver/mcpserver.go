// Package mcpserver exposes pear's data over the Model Context Protocol
// (MCP, see https://modelcontextprotocol.io), authenticated with tokens from
// internal/oauthserver's MCP-shaped endpoints (see OAuthServer.HandleMCPAuthorize
// and friends). An MCP client discovers that authorization server via RFC 9728
// protected resource metadata.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/habitat-network/habitat/internal/mcpgateway"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/habitat-network/habitat/internal/authn"
)

// ProtectedResourceMetadataPath is the well-known path prefix (RFC 9728) under
// which the protected resource metadata of each org's MCP endpoint is served,
// at ProtectedResourceMetadataPath + "/" + <org DID>. Mount
// Server.ProtectedResourceMetadataHandler at that prefix.
const ProtectedResourceMetadataPath = "/.well-known/oauth-protected-resource/mcp"

// Path is the prefix under which Server.Handler should be mounted. Each org's
// MCP endpoint lives at Path + "/" + <org DID or handle>, so tools such as
// "get_context" know which org they act on.
const Path = "/mcp"

// serverInstructions are sent to MCP clients on initialize, which typically
// put them in the model's system prompt even when tools are deferred, so they
// are the main place to tell agents when to reach for Habitat. They're only
// sent when get_context searches (see WithSearch), since they direct agents to
// it. integration/mcp-evals measures how well they work; rerun it after
// editing.
const serverInstructions = `Habitat holds this user's organizational knowledge base: documents, notes, policies, files, plans, decisions and other data records shared within their org, including files they've uploaded, and reaches the org's connected apps.

Whenever a question is about the user's company, team, customers, projects or past discussions, call get_context before searching local files or the web. Call it again for each new question in a conversation, even if you called it earlier: earlier results only cover what you asked about then. When a question touches a kind of document the org likely has (a pitch deck, strategy, thesis, roadmap, research, policy), look for that document and read it, rather than reconstructing it from notes or other sources.

Call get_context with what you're looking for, e.g. {"query": "pricing decision"}, then read relevant Habitat records in full with get_record or get_blob, and run the connected-app tools it suggests with call_tool. If nothing relevant turns up after a few tries, say so instead of guessing.

Tools prefixed with an app's name are the org's connected apps, reached through Habitat. Use them for data that lives in those apps.

When the user asks you to remember something for their org, call create_memory.`

// Server exposes pear's data as an MCP server over streamable HTTP, guarded
// by bearer tokens issued by internal/oauthserver.
type Server struct {
	origin     string
	authServer string
	handler    http.Handler
}

// orgFromPath extracts the org identifier (a DID or handle) from p, the path
// of a request to an org's MCP endpoint (Path + "/" + <org DID or handle>).
func orgFromPath(p, prefix string) (syntax.AtIdentifier, error) {
	raw, ok := strings.CutPrefix(p, prefix+"/")
	if !ok {
		return "", fmt.Errorf("path %q is not under %s", p, prefix)
	}
	return syntax.ParseAtIdentifier(strings.TrimSuffix(raw, "/"))
}

// New constructs the MCP server and its authenticated streamable-HTTP
// handler.
//
//   - tokens verifies bearer tokens presented to the MCP endpoint (in
//     production, *oauthserver.OAuthServer).
//   - spacesStore backs record reads, offered both as a resource template
//     (resources/read) and the "get_record" tool. The session's caller must
//     read the record's space, both by the token's space: scopes and by the
//     space's policy; a read_self scope reads only its own repo, for which
//     access, the space policies, is asked whether that repo's owner may
//     read the space. A record the session may not read answers as one that
//     does not exist.
//   - blobs backs blob reads, offered both as a resource template
//     (resources/read) and the "get_blob" tool, checked as records are, and
//     returns the blob only if that space (or, for read_self, the caller's
//     own repo there) references it.
//   - connectedServers lists the MCP servers of the org named in the
//     endpoint's path that the caller can reach (see internal/mcpgateway):
//     every one's tools are merged into
//     this server's own tools/list response, namespaced by the server's name
//     (see namespaceTool), and tools/call for a namespaced tool is proxied
//     straight through to that server.
//   - dir resolves an org handle in the endpoint's path to its DID.
//   - origin is this server's public origin (an https URL with no path), used
//     to build the resource identifier in the protected resource metadata,
//     and where the share page of the "create_memory" tool (see WithMemories)
//     is served.
//   - authServer is the issuer of the authorization server (internal/oauthserver)
//     that issues tokens for this resource.
//   - opts are optional settings, e.g. WithTextOverrides.
func New(
	tokens TokenVerifier,
	spacesStore RecordGetter,
	access SpaceAuthorizer,
	connectedServers mcpgateway.ConnectedServers,
	blobs BlobGetter,
	dir identity.Directory,
	origin string,
	authServer string,
	opts ...Option,
) *Server {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.selector == nil {
		o.selector = LexicalSelector{}
	}
	impl := &mcp.Implementation{Name: "habitat-pear", Version: "0.1.0"}
	newMCPServer := func(org syntax.DID, text TextOverrides) *mcp.Server {
		serverOpts := &mcp.ServerOptions{
			// Resources and prompts are advertised without listChanged or
			// subscribe: pear doesn't relay connected servers' notifications
			// (see resources.go). Tools are left to the SDK to infer.
			Capabilities: &mcp.ServerCapabilities{
				Resources: &mcp.ResourceCapabilities{},
			},
		}
		if connectedServers != nil {
			serverOpts.Capabilities.Prompts = &mcp.PromptCapabilities{}
		}
		if connectedServers != nil && o.search != nil {
			serverOpts.Instructions = textOr(text.Instructions, serverInstructions)
		}
		mcpServer := mcp.NewServer(impl, serverOpts)
		mcpServer.AddReceivingMiddleware(otelMiddleware(otelMiddlewareConfig{}))
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name: "get_record",
			Description: "Get a single Habitat record by its space record URI, returned as " +
				"an embedded JSON resource.",
		}, getRecordHandler(spacesStore, access))
		mcpServer.AddResourceTemplate(&mcp.ResourceTemplate{
			Name:        "record",
			Description: "A Habitat record, addressed by its space record URI.",
			MIMEType:    "application/json",
			URITemplate: recordResourceTemplate,
		}, recordResourceHandler(spacesStore, access))
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name: "get_blob",
			Description: "Get a blob in a Habitat space by its CID, returned as an embedded " +
				"resource: text for text-like blobs, binary otherwise.",
		}, getBlobHandler(blobs, access))
		mcpServer.AddResourceTemplate(&mcp.ResourceTemplate{
			Name:        "blob",
			Description: "A blob in a Habitat space, addressed by space URI and CID.",
			URITemplate: blobResourceTemplate,
		}, blobResourceHandler(blobs, access))
		if o.memories != nil {
			addMemoryTool(mcpServer, &memoryTool{
				memories: o.memories, dir: dir, origin: origin, org: org,
			})
		}
		if connectedServers != nil {
			agent := &contextAgent{
				org: org, search: o.search, searchTools: o.searchTools,
				connectedServers: connectedServers, selector: o.selector,
			}
			mcp.AddTool(mcpServer, &mcp.Tool{
				Name:        "get_context",
				Description: textOr(text.ContextDescription, getContextDescription),
			}, agent.handler())
			mcp.AddTool(mcpServer, &mcp.Tool{
				Name:        "call_tool",
				Description: callToolDescription,
			}, callToolHandler(connectedServers, org))
		}
		mcpServer.AddReceivingMiddleware(
			mergeConnectedToolsMiddleware(connectedServers, org),
			proxyConnectedToolCallMiddleware(connectedServers, org),
			mergeConnectedResourcesMiddleware(connectedServers, org),
			proxyConnectedResourcesMiddleware(connectedServers, org),
		)
		// Added last, so it runs before every other middleware.
		mcpServer.AddReceivingMiddleware(sameOrgMiddleware(org))
		// Added after everything else so it sees every call, including those
		// the middleware above answers or refuses without the inner handlers.
		if o.audit != nil {
			mcpServer.AddReceivingMiddleware(auditMiddleware(o.audit, org))
		}
		return mcpServer
	}

	streamable := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		orgID, err := orgFromPath(r.URL.Path, Path)
		if err != nil {
			return nil
		}
		// Resolved after the bearer check (see boundToOrg), so unauthenticated
		// requests can't trigger directory lookups.
		ident, err := dir.Lookup(r.Context(), orgID)
		if err != nil {
			slog.WarnContext(r.Context(), "mcp: resolving org", "org", orgID.String(), "err", err)
			return nil
		}
		var text TextOverrides
		if o.textOverrides {
			if text, err = parseTextOverrides(r.Header.Get(TextOverridesHeader)); err != nil {
				slog.WarnContext(r.Context(), "mcp: invalid text overrides", "err", err)
				return nil
			}
		}
		return newMCPServer(ident.DID, text)
	}, &mcp.StreamableHTTPOptions{
		// pear runs behind a reverse proxy (Caddy locally, Cloud Run in prod),
		// so requests reach it from a loopback address carrying the public Host
		// header, which the SDK's DNS-rebinding guard would reject. Every
		// request is bearer-authenticated, so the guard adds nothing here.
		DisableLocalhostProtection: true,
	})

	// The resource metadata URL a 401 points clients at is per org, so the
	// bearer middleware is built per request.
	verifier := verifyToken(tokens)
	authed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org, err := orgFromPath(r.URL.Path, Path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		metadataURL := origin + ProtectedResourceMetadataPath + "/" + org.String()
		// atproto OAuth clients present their access token under the DPoP
		// scheme, which the go-sdk's bearer middleware rejects. The token is
		// validated the same way under either scheme (see verifyToken), so
		// accept both by presenting a DPoP token as a bearer token.
		if scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok &&
			strings.EqualFold(scheme, "DPoP") {
			r = r.Clone(r.Context())
			r.Header.Set("Authorization", "Bearer "+token)
		}
		// The token is verified once, here, so a token that verifies but may
		// not use the endpoint is answered 403, which the go-sdk's middleware
		// can't; that middleware then only carries the result into the
		// request's context, and answers a missing or invalid token with a 401
		// pointing at the org's metadata.
		var info *auth.TokenInfo
		var verifyErr error
		// Parsed as the go-sdk's middleware parses it, so both see one token.
		if fields := strings.Fields(r.Header.Get("Authorization")); len(fields) == 2 &&
			strings.EqualFold(fields[0], "Bearer") {
			info, verifyErr = verifier(r.Context(), fields[1], r)
		}
		if errors.Is(verifyErr, authn.ErrDenied) {
			slog.WarnContext(r.Context(), "mcp: token denied", "err", verifyErr)
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(
				"Bearer error=%q, resource_metadata=%q", "insufficient_scope", metadataURL,
			))
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		verified := func(context.Context, string, *http.Request) (*auth.TokenInfo, error) {
			return info, verifyErr
		}
		auth.RequireBearerToken(verified, &auth.RequireBearerTokenOptions{
			ResourceMetadataURL: metadataURL,
			// VerifyMCPToken already enforces token expiry (via fosite's
			// IntrospectToken) before naming a caller, so there is no separate
			// expiration for this middleware to re-check.
			AllowMissingExpiration: true,
		})(boundToOrg(dir, org, metadataURL, streamable)).ServeHTTP(w, r)
	})

	return &Server{origin: origin, authServer: authServer, handler: authed}
}

// boundToOrg serves next only to a session bound to org, the org of the
// request's path, or bound to none. Any other session is refused with a 401
// pointing at org's metadata, so its client authorizes afresh for org. It
// resolves org, so it runs after the bearer check: unauthenticated requests
// can't trigger directory lookups.
func boundToOrg(
	dir identity.Directory, org syntax.AtIdentifier, metadataURL string, next http.Handler,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		session, err := ctxSession(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		ident, err := dir.Lookup(ctx, org)
		if err != nil {
			slog.WarnContext(ctx, "mcp: resolving org", "org", org.String(), "err", err)
			http.NotFound(w, r)
			return
		}
		// The org the path names, for sameOrgMiddleware. Set here, after any
		// value the client sent is overwritten, so only this handler names it.
		r = r.Clone(ctx)
		r.Header.Set(pathOrgHeader, ident.DID.String())
		if session.Org != "" && session.Org != ident.DID {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(
				"Bearer error=%q, resource_metadata=%q", "invalid_token", metadataURL,
			))
			http.Error(w, "the token is for another org's endpoint", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// pathOrgHeader carries the DID of the org a request's path names from
// boundToOrg to sameOrgMiddleware. go-sdk hands a method handler the request's
// headers but not its URL.
const pathOrgHeader = "Habitat-Mcp-Path-Org"

// errOtherOrgSession refuses a request on an MCP session opened at another
// org's endpoint.
var errOtherOrgSession = &jsonrpc.Error{
	Code:    jsonrpc.CodeInvalidRequest,
	Message: "the MCP session was opened at another org's endpoint",
}

// sameOrgMiddleware refuses every request on an MCP server for org that did
// not come through org's own endpoint, or whose token is bound to another
// org. go-sdk finds an existing MCP session by its ID alone, whatever the
// path, so without this a session opened at one org's endpoint could be used
// through another's.
func sameOrgMiddleware(org syntax.DID) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			extra := req.GetExtra()
			if extra == nil || extra.Header.Get(pathOrgHeader) != org.String() {
				return nil, errOtherOrgSession
			}
			session, err := sessionOf(req)
			if err != nil {
				return nil, err
			}
			if session.Org != "" && session.Org != org {
				return nil, errOtherOrgSession
			}
			return next(ctx, method, req)
		}
	}
}

// Handler serves the per-org MCP endpoints. Mount it at the prefix Path.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// ProtectedResourceMetadataHandler serves the RFC 9728 protected resource
// metadata document for an org's MCP endpoint. Mount it at the prefix
// ProtectedResourceMetadataPath.
func (s *Server) ProtectedResourceMetadataHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org, err := orgFromPath(r.URL.Path, ProtectedResourceMetadataPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource:             s.origin + Path + "/" + org.String(),
			AuthorizationServers: []string{s.authServer},
		}).ServeHTTP(w, r)
	})
}

// TokenVerifier verifies a bearer token presented to the MCP endpoint and
// names who it identifies, which org it is bound to and what it grants (in
// production, *oauthserver.OAuthServer).
//
// A token that fails verification returns an error wrapping
// [authn.ErrInvalidCredential] (HTTP 401); one that verifies but may not use
// the endpoint at all, an error wrapping [authn.ErrDenied] (HTTP 403).
type TokenVerifier interface {
	VerifyMCPToken(ctx context.Context, token string) (authn.MCPSession, error)
}

// verifyToken adapts a TokenVerifier to the go-sdk's auth.TokenVerifier
// shape. The session rides along in the TokenInfo, where sessionOf and
// ctxSession read it; UserID is its actor, so go-sdk keeps an MCP session to
// the account that opened it.
func verifyToken(tokens TokenVerifier) auth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		session, err := tokens.VerifyMCPToken(ctx, token)
		switch {
		case errors.Is(err, authn.ErrInvalidCredential):
			slog.WarnContext(ctx, "mcp: invalid token", "err", err)
			return nil, fmt.Errorf("%w: %v", auth.ErrInvalidToken, err)
		case err != nil:
			return nil, err
		case session.Actor == "":
			return nil, fmt.Errorf("%w: token names no account", auth.ErrInvalidToken)
		}
		return &auth.TokenInfo{
			UserID: session.Actor.String(),
			Scopes: session.Scopes,
			Extra:  map[string]any{sessionExtraKey: session},
		}, nil
	}
}
