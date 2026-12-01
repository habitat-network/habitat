package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/opensocial"
)

// UpdateServer implements network.habitat.mcp.updateServer.
func (p *PearServer) UpdateServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth),
	).Validate(w, r)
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
	if !p.requireConfigure(
		ctx,
		w,
		org,
		credInfo.Subject,
		opensocial.ActionMcpConfigure,
		"network.habitat.mcp.updateServer",
	) {
		return
	}

	var update mcpgateway.ServerUpdate
	if input.Description != "" {
		update.Description = &input.Description
	}
	if input.Url != "" {
		update.URL = &input.Url
	}

	server, err := p.mcpGatewayStore.UpdateServer(
		ctx,
		org,
		mcpgateway.ServerName(input.Id),
		update,
	)
	if errors.Is(err, mcpgateway.ErrServerNotFound) {
		httpx.WriteError(ctx, w, "NotFound", "mcp server not found", http.StatusNotFound)
		return
	} else if mcpgateway.IsConfigError(err) {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("update mcp server: %w", err))
		return
	}

	httpx.WriteJSON(ctx, w, habitat.NetworkHabitatMcpUpdateServerOutput{
		Server: mcpServerToAPI(server),
	})
}
