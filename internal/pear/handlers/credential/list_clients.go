package credential

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// ListClients implements network.habitat.credential.listClients: the org's
// own clients, with the providers that sign in through each one's app. The
// store never returns a client's secret.
func ListClients(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var params habitat.NetworkHabitatCredentialListClientsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.credential.listClients") {
		return
	}

	clients, err := s.Credentials.ListClients(ctx, org)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list clients: %w", err))
		return
	}
	byApp := providersByApp(s)
	out := make([]habitat.NetworkHabitatCredentialListClientsClient, 0, len(clients))
	for _, c := range clients {
		if _, ok := byApp[c.App]; !ok {
			continue
		}
		out = append(out, habitat.NetworkHabitatCredentialListClientsClient{
			Id:        string(c.ID),
			App:       string(c.App),
			ClientId:  c.ClientID,
			Providers: append([]string{}, byApp[c.App]...),
		})
	}
	httpx.WriteJSON(ctx, w, http.StatusOK,
		habitat.NetworkHabitatCredentialListClientsOutput{Clients: out})
}

// providersByApp maps each app with a non-private provider to its providers.
// A client of any other app (a custom MCP server's) belongs to the gateway,
// not to these methods.
func providersByApp(s *services.Services) map[credentials.AppID][]string {
	byApp := map[credentials.AppID][]string{}
	for _, p := range s.CredentialProviders.All() {
		if p.App != "" && !p.Private {
			byApp[p.App] = append(byApp[p.App], string(p.ID))
		}
	}
	return byApp
}
