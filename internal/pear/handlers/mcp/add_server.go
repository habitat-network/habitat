package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// AddServer implements network.habitat.mcp.addServer.
func AddServer(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var input habitat.NetworkHabitatMcpAddServerInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if input.Name == "" || (input.Preset == "" && (input.Url == "" || input.AuthType == "")) {
		httpx.WriteInvalidRequest(ctx, w, "missing required fields", nil)
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.mcp.addServer") {
		return
	}

	server, err := s.MCPGatewayStore.AddServer(ctx, org, mcpgateway.NewServer{
		Name:         input.Name,
		Description:  input.Description,
		URL:          input.Url,
		AuthType:     mcpgateway.AuthType(input.AuthType),
		Provider:     credentials.ProviderID(input.Preset),
		ClientID:     input.ClientId,
		ClientSecret: input.ClientSecret,
		Actor:        member,
	})
	if mcpgateway.IsConfigError(err) {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("add mcp server: %w", err))
		return
	}

	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatMcpAddServerOutput{
		Server: mcpServerToAPI(server),
	})
}
