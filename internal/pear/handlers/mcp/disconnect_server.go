package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// DisconnectServer implements network.habitat.mcp.disconnectServer.
func DisconnectServer(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var input habitat.NetworkHabitatMcpDisconnectServerInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if input.Id == "" {
		httpx.WriteInvalidRequest(ctx, w, "missing required fields", nil)
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.mcp.disconnectServer") {
		return
	}

	err := s.MCPGatewayStore.DisconnectServer(
		ctx,
		member,
		org,
		mcpgateway.ServerName(input.Id),
	)
	if errors.Is(err, mcpgateway.ErrNotConnected) {
		httpx.WriteError(ctx, w, "NotFound", "not connected to mcp server", http.StatusBadRequest)
		return
	} else if errors.Is(err, mcpgateway.ErrServerNotFound) {
		httpx.WriteError(ctx, w, "NotFound", "mcp server not found", http.StatusBadRequest)
		return
	} else if errors.Is(err, mcpgateway.ErrManualServer) {
		httpx.WriteInvalidRequest(ctx, w, "disconnect from mcp server", err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("disconnect from mcp server: %w", err))
		return
	}
}
