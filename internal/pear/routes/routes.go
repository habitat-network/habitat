// Package routes lists every route pear serves.
package routes

import (
	"net/http"

	"github.com/gorilla/mux"

	"github.com/habitat-network/habitat/internal/identity"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/mcpserver"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/handlers/actor"
	"github.com/habitat-network/habitat/internal/pear/handlers/atgrp"
	"github.com/habitat-network/habitat/internal/pear/handlers/credential"
	"github.com/habitat-network/habitat/internal/pear/handlers/llm"
	"github.com/habitat-network/habitat/internal/pear/handlers/mcp"
	"github.com/habitat-network/habitat/internal/pear/handlers/org"
	"github.com/habitat-network/habitat/internal/pear/handlers/relationship"
	"github.com/habitat-network/habitat/internal/pear/handlers/search"
	"github.com/habitat-network/habitat/internal/pear/handlers/session"
	"github.com/habitat-network/habitat/internal/pear/handlers/space"
	"github.com/habitat-network/habitat/internal/pear/handlers/wellknown"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/webui"
)

// Register adds every route pear serves to m, with ui serving the /ui/ pages
// and the browser half of the OAuth flows. Order matters where routes
// overlap: the one registered first wins.
func Register(m *mux.Router, s *services.Services, ui *webui.UI) {
	// Canonical liveness endpoint. Registered before any auth-gated routes so
	// it stays reachable without credentials.
	m.Handle("/health", handlers.Adapt(s, wellknown.Health))

	RegisterHandlers(m, s)

	m.Handle("/xrpc/network.habitat.emaildomain.createOrg", handlers.Adapt(s, org.CreateOrg))
	// Server-side client-metadata proxy for the management frontend.
	m.Handle("/client-metadata", handlers.Adapt(s, wellknown.GetClientMetadata))

	// Hive identities' DID documents and handles, by host or by header.
	m.Host("{opaqueID:.+}." + s.Config.HiveDomain).
		Path("/.well-known/did.json").
		HandlerFunc(s.Identity.ServeDIDDoc)
	m.Host("{handle:.+}." + s.Config.HiveDomain).
		Path("/.well-known/atproto-did").
		HandlerFunc(s.Identity.ServeHandle)
	m.Headers(identity.HabitatHostHeader, "").
		Path("/.well-known/did.json").
		HandlerFunc(s.Identity.ServeDIDDoc)
	m.Headers(identity.HabitatHostHeader, "").
		Path("/.well-known/atproto-did").
		HandlerFunc(s.Identity.ServeHandle)

	m.Handle("/.well-known/did.json", handlers.Adapt(s, wellknown.HostDID))
	m.Handle("/client-metadata.json", handlers.Adapt(s, wellknown.OAuthClientMetadata))

	// pear's OAuth server.
	o := s.OAuthServer
	m.HandleFunc("/.well-known/oauth-authorization-server", o.HandleAuthServerMetadata)
	m.HandleFunc("/.well-known/oauth-protected-resource", o.HandleProtectedResourceMetadata)
	// The browser half of the OAuth flows and the /ui/ pages are Kernel routes,
	// because they need the Laravel session; the machine-facing endpoints stay
	// on this router. They are mounted ahead of the /mcp/ and /xrpc/ prefixes
	// below: gorilla/mux takes the first match, and /mcp/oauth/authorize would
	// otherwise reach the MCP server.
	for _, p := range ui.Paths() {
		m.Handle(p, ui)
	}
	m.PathPrefix("/ui/").Handler(ui)
	m.HandleFunc("/oauth/par", o.HandlePAR)
	m.HandleFunc("/oauth/token", o.HandleToken)
	m.HandleFunc("/oauth/forget-login", o.HandleForgetLogin).Methods(http.MethodPost)

	// MCP (Model Context Protocol) server. Its endpoints match what MCP
	// clients expect (dynamic client registration, no PAR) but share the
	// OAuth server's provider, storage, and sign-in with the atproto
	// endpoints above; see internal/oauthserver/mcp.go.
	m.HandleFunc(oauthserver.MCPMetadataPath, o.HandleMCPMetadata)
	m.HandleFunc(oauthserver.MCPRegisterPath, o.HandleMCPRegister).Methods(http.MethodPost)
	// MCP-issued tokens share the atproto endpoints' token handler, which
	// tells the two kinds of client apart itself.
	m.HandleFunc(oauthserver.MCPTokenPath, o.HandleToken).Methods(http.MethodPost)
	m.PathPrefix(mcpserver.ProtectedResourceMetadataPath + "/").
		Handler(s.MCPServer.ProtectedResourceMetadataHandler())
	m.PathPrefix(mcpserver.Path + "/").Handler(s.MCPServer.Handler())

	// The methods pear does not serve itself are forwarded to the PDS that
	// hosts them. Registered after RegisterHandlers, which is what lets
	// com.atproto.repo.uploadBlob be served locally instead.
	m.PathPrefix("/xrpc/com.atproto.repo.").Handler(s.PDSForwarding)
	m.PathPrefix("/xrpc/com.atproto.sync.").Handler(s.PDSForwarding)

	m.HandleFunc("/xrpc/com.atproto.server.getServiceAuth", s.Identity.GetServiceAuth)
	m.HandleFunc("/xrpc/com.atproto.identity.resolveDid", s.Identity.ResolveDID)
	m.HandleFunc("/xrpc/com.atproto.identity.resolveHandle", s.Identity.ResolveHandle)
	m.HandleFunc("/xrpc/com.atproto.identity.resolveIdentity", s.Identity.ResolveIdentity)

	// gorilla/mux only runs middleware for requests that match a route, so an
	// XRPC method pear has no handler for (e.g. an app's own NSID reached via
	// Atproto-Proxy) would skip both the CORS and service-proxy middleware:
	// the browser's preflight gets a bare 404 with no
	// Access-Control-Allow-Origin. This catch-all, registered last, makes
	// those requests match a route so the middleware runs; unproxied requests
	// still 404.
	m.PathPrefix("/xrpc/").HandlerFunc(http.NotFound)
}

// RegisterHandlers adds the routes served by internal/pear/handlers to m.
// Tests serve these alone.
func RegisterHandlers(m *mux.Router, s *services.Services) {
	handle := func(path string, fn handlers.Func) *mux.Route {
		return m.Handle(path, handlers.Adapt(s, fn))
	}

	// Spaces
	// Habitat extensions with no com.atproto.space equivalent: full-text search
	// and the org-wide event stream (the proposal has no cross-space stream).
	handle("/xrpc/network.habitat.space.searchRecords", space.SearchRecords)
	handle("/xrpc/network.habitat.space.getSnapshot", space.GetSnapshot).
		Methods(http.MethodGet)
	handle("/xrpc/network.habitat.space.subscribe", space.Subscribe).
		Methods(http.MethodGet)
	handle("/xrpc/network.habitat.repo.uploadBlob", space.UploadBlob)

	// Profiles
	handle("/xrpc/network.habitat.actor.getProfiles", actor.GetProfiles).
		Methods(http.MethodGet)

	// Atmosphere Groups
	handle("/xrpc/org.atgrp.requestJoin", atgrp.RequestJoin)
	handle("/xrpc/org.atgrp.leaveGroup", atgrp.LeaveGroup)

	// Search configuration
	handle("/xrpc/network.habitat.search.listCollections", search.ListCollections)
	handle("/xrpc/network.habitat.search.addCollection", search.AddCollection)
	handle("/xrpc/network.habitat.search.removeCollection", search.RemoveCollection)

	// MCP gateway
	handle("/xrpc/network.habitat.mcp.addServer", mcp.AddServer)
	handle("/xrpc/network.habitat.mcp.updateServer", mcp.UpdateServer)
	handle("/xrpc/network.habitat.mcp.removeServer", mcp.RemoveServer)
	handle("/xrpc/network.habitat.mcp.listServers", mcp.ListServers)
	handle("/xrpc/network.habitat.mcp.startAuthorization", mcp.StartAuthorization)
	handle("/xrpc/network.habitat.mcp.disconnectServer", mcp.DisconnectServer)
	handle("/xrpc/network.habitat.mcp.search", mcp.Search)
	handle("/xrpc/network.habitat.mcp.debug", mcp.Debug)
	handle(mcpgateway.OAuthCallbackPath, mcp.OAuthCallback).Methods(http.MethodGet)

	// LLM connections
	handle("/xrpc/network.habitat.credential.addConnection", credential.AddConnection)
	handle("/xrpc/network.habitat.credential.listConnections", credential.ListConnections).Methods(http.MethodGet)
	handle("/xrpc/network.habitat.credential.grant", credential.Grant)
	handle("/xrpc/network.habitat.credential.startConnection", credential.StartConnection)
	handle("/xrpc/network.habitat.credential.completeConnection", credential.CompleteConnection)
	handle("/xrpc/network.habitat.credential.putIntegration", credential.PutIntegration)
	handle("/xrpc/network.habitat.credential.listIntegrations", credential.ListIntegrations).Methods(http.MethodGet)
	handle("/xrpc/network.habitat.credential.proxy", credential.Proxy)
	handle("/xrpc/network.habitat.credential.verifyWebhook", credential.VerifyWebhook)
	handle("/xrpc/network.habitat.llm.addConnection", llm.AddConnection)
	handle("/xrpc/network.habitat.llm.updateConnection", llm.UpdateConnection)
	handle("/xrpc/network.habitat.llm.removeConnection", llm.RemoveConnection)
	handle("/xrpc/network.habitat.llm.listConnections", llm.ListConnections)
	// The org's OpenAI-compatible API, routed to its connections.
	handle(llm.ModelsPath, llm.ListModels).Methods(http.MethodGet)
	handle(llm.ChatCompletionsPath, llm.CreateChatCompletion).
		Methods(http.MethodPost)

	// Credential role policies
	handle("/xrpc/network.habitat.credential.putRolePolicy", credential.PutRolePolicy)
	handle("/xrpc/network.habitat.credential.deleteRolePolicy", credential.DeleteRolePolicy)
	handle("/xrpc/network.habitat.credential.listRolePolicies", credential.ListRolePolicies)

	// Relationships
	handle("/xrpc/network.habitat.relationship.setUserRelation", relationship.SetUserRelation)
	handle("/xrpc/network.habitat.relationship.setSpaceRelation", relationship.SetSpaceRelation)
	handle("/xrpc/network.habitat.relationship.deleteRelation", relationship.DeleteRelation)
	handle("/xrpc/network.habitat.relationship.listRelations", relationship.ListRelations)
	handle("/xrpc/network.habitat.relationship.checkUserRelation", relationship.CheckUserRelation)
	handle(
		"/xrpc/network.habitat.relationship.checkSpaceRelation",
		relationship.CheckSpaceRelation,
	)
	handle("/xrpc/network.habitat.relationship.resolveRelations", relationship.ResolveRelations)
	handle("/xrpc/network.habitat.relationship.listRelatedSpaces", relationship.ListRelatedSpaces)
	handle(
		"/xrpc/network.habitat.relationship.resolveSpaces",
		relationship.ResolveSpaces,
	)

	// The permissioned-data proposal's methods (proposal 0016).
	handle("/xrpc/com.atproto.space.listSpaces", space.ListSpaces)
	handle("/xrpc/com.atproto.space.listWriters", space.ListWriters)
	handle("/xrpc/com.atproto.space.removeWriter", space.RemoveWriter)
	handle("/xrpc/com.atproto.space.putRecord", space.PutRecord)
	handle("/xrpc/com.atproto.space.createRecord", space.CreateRecord)
	handle("/xrpc/com.atproto.space.applyWrites", space.ApplyWrites)
	handle("/xrpc/com.atproto.space.getRecord", space.GetRecord)
	handle("/xrpc/com.atproto.space.getBlob", space.GetBlob)
	handle("/xrpc/com.atproto.space.listBlobs", space.ListBlobs)
	handle("/xrpc/com.atproto.space.listRecords", space.ListRecords)
	handle("/xrpc/com.atproto.space.deleteRecord", space.DeleteRecord)
	handle("/xrpc/com.atproto.space.listRepoOps", space.ListRepoOps)
	handle("/xrpc/com.atproto.space.getLatestCommit", space.GetLatestCommit)
	handle("/xrpc/com.atproto.space.getRepo", space.GetRepo)
	handle("/xrpc/com.atproto.space.getDelegationToken", space.GetDelegationToken)
	handle("/xrpc/com.atproto.space.clearRecords", space.ClearRecords)
	handle("/xrpc/com.atproto.space.importRepo", space.ImportRepo)
	handle("/xrpc/com.atproto.space.exportSpaceMeta", space.ExportSpaceMeta)
	handle("/xrpc/com.atproto.space.importSpaceMeta", space.ImportSpaceMeta)
	handle("/xrpc/com.atproto.space.authorizeSpaceSync", space.AuthorizeSpaceSync)
	handle("/xrpc/com.atproto.space.notifyRepoUpdate", space.NotifyWrite)
	handle(
		"/xrpc/com.atproto.space.notifyCredentialsRevoked", space.NotifyCredentialRevoked,
	)
	handle("/xrpc/com.atproto.repo.uploadBlob", space.UploadBlob)

	// com.atproto.server aliases
	handle("/xrpc/com.atproto.server.getSession", session.GetSession)

	// Space policies (proposal 0016): lifecycle is policy-agnostic under
	// com.atproto.space, member methods belong to the memberspace policy.
	handle("/xrpc/com.atproto.space.createSpace", space.CreateSpace)
	handle("/xrpc/com.atproto.space.updateSpace", space.UpdateSpace)
	handle("/xrpc/com.atproto.space.getSpace", space.GetSpace)
	handle("/xrpc/com.atproto.space.deleteSpace", space.DeleteSpace)
	handle("/xrpc/com.atproto.memberspace.putMembers", space.PutMembers)
	handle("/xrpc/com.atproto.memberspace.removeMembers", space.RemoveMembers)
	handle("/xrpc/com.atproto.memberspace.listMembers", space.ListMembers)
}
