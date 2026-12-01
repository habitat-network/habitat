package pearserver

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/opensocial"
)

// AddServer implements network.habitat.mcp.addServer.
func (p *PearServer) AddServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth),
	).Validate(w, r)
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
	if !p.requireConfigure(
		ctx,
		w,
		org,
		credInfo.Subject,
		opensocial.ActionMcpConfigure,
		"network.habitat.mcp.addServer",
	) {
		return
	}

	server, err := p.mcpGatewayStore.AddServer(ctx, org, mcpgateway.NewServer{
		Name:         input.Name,
		Description:  input.Description,
		URL:          input.Url,
		AuthType:     mcpgateway.AuthType(input.AuthType),
		Preset:       mcpgateway.Preset(input.Preset),
		ClientID:     input.ClientId,
		ClientSecret: input.ClientSecret,
	})
	if mcpgateway.IsConfigError(err) {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("add mcp server: %w", err))
		return
	}

	httpx.WriteJSON(ctx, w, habitat.NetworkHabitatMcpAddServerOutput{
		Server: mcpServerToAPI(server),
	})
}
