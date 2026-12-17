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

// UpdateServer implements network.habitat.mcp.updateServer.
func UpdateServer(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var input habitat.NetworkHabitatMcpUpdateServerInput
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
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.mcp.updateServer") {
		return
	}

	var update mcpgateway.ServerUpdate
	if input.Description != "" {
		update.Description = &input.Description
	}
	if input.Url != "" {
		update.URL = &input.Url
	}

	server, err := s.MCPGatewayStore.UpdateServer(
		ctx,
		org,
		mcpgateway.ServerName(input.Id),
		update,
	)
	if errors.Is(err, mcpgateway.ErrServerNotFound) {
		httpx.WriteError(ctx, w, "NotFound", "mcp server not found", http.StatusBadRequest)
		return
	} else if mcpgateway.IsConfigError(err) {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("update mcp server: %w", err))
		return
	}

	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatMcpUpdateServerOutput{
		Server: mcpServerToAPI(server),
	})

}
