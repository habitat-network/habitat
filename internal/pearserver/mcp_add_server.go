package pearserver

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/mcpgateway"
	"github.com/habitat-network/habitat/internal/opt"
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

	var input habitat.McpAddServer_Input
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if input.Name == "" ||
		(opt.Val(input.Preset) == "" && (opt.Val(input.Url) == "" || opt.Val(input.AuthType) == "")) {
		httpx.WriteInvalidRequest(ctx, w, "missing required fields", nil)
		return
	}
	if !p.requireConfigure(
		ctx,
		w,
		org,
		credInfo.Subject,
		"network.habitat.mcp.addServer",
	) {
		return
	}

	server, err := p.mcpGatewayStore.AddServer(ctx, org, mcpgateway.NewServer{
		Name:         input.Name,
		Description:  opt.Val(input.Description),
		URL:          opt.Val(input.Url),
		AuthType:     mcpgateway.AuthType(opt.Val(input.AuthType)),
		Preset:       mcpgateway.Preset(opt.Val(input.Preset)),
		ClientID:     opt.Val(input.ClientId),
		ClientSecret: opt.Val(input.ClientSecret),
	})
	if mcpgateway.IsConfigError(err) {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("add mcp server: %w", err))
		return
	}

	httpx.WriteJSON(ctx, w, habitat.McpAddServer_Output{
		Server: new(mcpServerToAPI(server)),
	})
}
