package mcp

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// StartAuthorization implements network.habitat.mcp.startAuthorization.
func StartAuthorization(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var input habitat.NetworkHabitatMcpStartAuthorizationInput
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
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.mcp.startAuthorization") {
		return
	}

	// A member connects to a token server by giving their token, which
	// connects them right away, and to an OAuth server by authorizing at the
	// URL returned.
	name := mcpgateway.ServerName(input.Id)
	var authorizationURL string
	var err error
	if input.Token != "" {
		err = s.MCPGatewayStore.ConnectWithToken(ctx, member, org, name, input.Token)
	} else {
		authorizationURL, err = s.MCPGatewayStore.StartAuthorization(
			ctx, member, org, name,
		)
	}
	if errors.Is(err, mcpgateway.ErrServerNotFound) {
		httpx.WriteError(ctx, w, "NotFound", "mcp server not found", http.StatusBadRequest)
		return
	} else if errors.Is(err, mcpgateway.ErrManualServer) || mcpgateway.IsConfigError(err) {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}

	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatMcpStartAuthorizationOutput{
		AuthorizationUrl: authorizationURL,
	})

}
