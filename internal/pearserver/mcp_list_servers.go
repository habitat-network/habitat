package pearserver

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
)

// ListServers implements network.habitat.mcp.listServers.
func (p *PearServer) ListServers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := p.groupHostCaller(w, r)
	if !ok {
		return
	}

	var params habitat.NetworkHabitatMcpListServersParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
	if !ok {
		return
	}
	if !p.requireGroupMethod(w, r, caller, org, "network.habitat.mcp.listServers") {
		return
	}

	servers, err := p.mcpGatewayStore.ListServers(ctx, org, member)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list mcp servers: %w", err))
		return
	}

	out := make([]habitat.NetworkHabitatMcpListServersServerWithStatus, len(servers))
	for i, server := range servers {
		out[i] = habitat.NetworkHabitatMcpListServersServerWithStatus{
			Server:    mcpServerToAPI(server.Server),
			Connected: server.Connected,
		}
	}

	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatMcpListServersOutput{Servers: out})
}
