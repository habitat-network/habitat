package oauthserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/utils"
)

// MCPConsentToolsPath is where the consent page fetches one connected
// server's tools (see HandleMCPConsentTools).
const MCPConsentToolsPath = "/oauth/consent/mcp-tools"

// ConnectedServers is what the consent screen for an MCP client needs of the
// MCP gateway: the servers a member is connected to in an org, and a
// server's tools.
type ConnectedServers interface {
	// ListConnectedServers returns the servers did is connected to in org.
	ListConnectedServers(ctx context.Context, did, org syntax.DID) ([]*mcpgateway.Server, error)
	// ListTools lists the tools of did's connected server name in org, live
	// from the server.
	ListTools(
		ctx context.Context, did, org syntax.DID, name mcpgateway.ServerName,
	) ([]ToolInfo, error)
}

// ToolInfo is one tool of a connected server, as the consent page shows it.
type ToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// WithConnectedServers sets where the consent screen for MCP clients finds a
// member's connected servers. It is applied once the gateway store exists,
// after the server is built; without it no server is connected.
func WithConnectedServers(s ConnectedServers) utils.Opt[OAuthServer] {
	return func(o *OAuthServer) { o.connectedServers = s }
}

// consentServer is one connected server listed on the consent page.
type consentServer struct {
	Name        mcpgateway.ServerName `json:"name"`
	Description string                `json:"description"`
}

// consentOrg is the org an MCP client asks to act in.
type consentOrg struct {
	DID    syntax.DID `json:"did"`
	Handle string     `json:"handle"`
}

// connectingMember is whose connections an authorization reaches connected
// servers as: the member who authorized a group session, else the subject.
func (p loginProof) connectingMember() syntax.DID {
	if p.Authorizer != "" {
		return p.Authorizer
	}
	return p.Subject
}

// listConnectedServers returns the servers member is connected to in org.
func (o *OAuthServer) listConnectedServers(
	ctx context.Context, member, org syntax.DID,
) ([]*mcpgateway.Server, error) {
	if o.connectedServers == nil {
		return nil, nil
	}
	servers, err := o.connectedServers.ListConnectedServers(ctx, member, org)
	if err != nil {
		return nil, fmt.Errorf("list connected servers: %w", err)
	}
	return servers, nil
}

// mcpConsentDetails are what the consent page shows an MCP client's request
// besides the client: the org and the user's connected servers there.
func (o *OAuthServer) mcpConsentDetails(
	ctx context.Context, pending pendingConsent,
) (map[string]any, error) {
	org, err := o.mcpOrgOf(pending.requester.GetGrantedAudience())
	if err != nil {
		return nil, fmt.Errorf("MCP request has no org: %w", err)
	}
	id, err := o.directory.LookupDID(ctx, org)
	if err != nil {
		return nil, fmt.Errorf("resolve org %s: %w", org, err)
	}
	servers, err := o.listConnectedServers(ctx, pending.proof.connectingMember(), org)
	if err != nil {
		return nil, err
	}
	listed := make([]consentServer, 0, len(servers))
	for _, s := range servers {
		listed = append(listed, consentServer{Name: s.Name, Description: s.Description})
	}
	return map[string]any{
		"org":     consentOrg{DID: org, Handle: id.Handle.String()},
		"servers": listed,
	}, nil
}

// chosenMCPScopes validates the mcp_* scopes the user chose on the consent
// page: each must parse and, unless a wildcard, name a server the user is
// connected to in the request's org. It returns them in canonical form.
func (o *OAuthServer) chosenMCPScopes(
	ctx context.Context, pending pendingConsent, raws []string,
) ([]string, error) {
	if len(raws) == 0 {
		return nil, nil
	}
	org, err := o.mcpOrgOf(pending.requester.GetGrantedAudience())
	if err != nil {
		return nil, fmt.Errorf("MCP request has no org: %w", err)
	}
	servers, err := o.listConnectedServers(ctx, pending.proof.connectingMember(), org)
	if err != nil {
		return nil, err
	}
	var chosen []string
	for _, raw := range raws {
		s, ok, err := scope.ParseMCP(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errInvalidMCPConsent, err)
		}
		if !ok {
			return nil, fmt.Errorf("%w: %q is not an mcp_* scope", errInvalidMCPConsent, raw)
		}
		if s.Server != scope.AnyMCPServer && !slices.ContainsFunc(
			servers, func(c *mcpgateway.Server) bool { return string(c.Name) == string(s.Server) },
		) {
			return nil, fmt.Errorf("%w: not connected to %q", errInvalidMCPConsent, s.Server)
		}
		if canonical := s.String(); !slices.Contains(chosen, canonical) {
			chosen = append(chosen, canonical)
		}
	}
	return chosen, nil
}

// errInvalidMCPConsent is an mcp_* scope chosen at consent that the user
// can't grant.
var errInvalidMCPConsent = errors.New("invalid mcp scope choice")

// HandleMCPConsentTools lists one connected server's tools for the consent
// page, for an MCP client's pending request:
// GET MCPConsentToolsPath?server=<name> returns {tools: [{name, description}]}.
// It is authorized by the same cookies as HandleConsent, and only for a
// server the signed-in user is connected to in the request's org (404
// otherwise). A server that can't be listed is a 502.
func (o *OAuthServer) HandleMCPConsentTools(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	pending, ok := o.loadPendingConsent(w, r)
	if !ok {
		return
	}
	org, err := o.mcpOrgOf(pending.requester.GetGrantedAudience())
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "not an MCP authorization request", err)
		return
	}
	member := pending.proof.connectingMember()
	servers, err := o.listConnectedServers(ctx, member, org)
	if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	name := mcpgateway.ServerName(r.URL.Query().Get("server"))
	if !slices.ContainsFunc(servers, func(s *mcpgateway.Server) bool { return s.Name == name }) {
		httpx.WriteError(ctx, w, "NotFound", "not connected to that server", http.StatusNotFound)
		return
	}
	tools, err := o.connectedServers.ListTools(ctx, member, org, name)
	if err != nil {
		slog.WarnContext(ctx, "consent: listing connected server's tools",
			"server", string(name), "err", err)
		httpx.WriteError(
			ctx, w, "BadGateway", fmt.Sprintf("couldn't list %s's tools", name),
			http.StatusBadGateway,
		)
		return
	}
	if tools == nil {
		tools = []ToolInfo{}
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, map[string]any{"tools": tools})
}
