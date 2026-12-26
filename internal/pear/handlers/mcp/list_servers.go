package mcp

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// ListServers implements network.habitat.mcp.listServers.
func ListServers(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var params habitat.NetworkHabitatMcpListServersParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.mcp.listServers") {
		return
	}

	servers, err := s.MCPGatewayStore.ListServers(ctx, org, member)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list mcp servers: %w", err))
		return
	}

	out := make([]habitat.NetworkHabitatMcpListServersServerWithStatus, len(servers))
	for i, server := range servers {
		out[i] = habitat.NetworkHabitatMcpListServersServerWithStatus{
			Server:       mcpServerToAPI(server.Server),
			Connected:    server.Connected,
			ConnectionId: string(server.ConnectionID),
		}
	}

	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatMcpListServersOutput{Servers: out})
}
