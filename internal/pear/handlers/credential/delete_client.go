package credential

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// DeleteClient implements network.habitat.credential.deleteClient.
func DeleteClient(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialDeleteClientInput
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
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.credential.deleteClient") {
		return
	}

	clients, err := s.Credentials.ListClients(ctx, org)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list clients: %w", err))
		return
	}
	byApp := providersByApp(s)
	managed := slices.ContainsFunc(clients, func(c credentials.OrgClient) bool {
		_, ok := byApp[c.App]
		return c.ID == credentials.ClientID(input.Id) && ok
	})
	if !managed {
		httpx.WriteError(ctx, w, "ClientNotFound", "client not found", http.StatusNotFound)
		return
	}

	err = s.Credentials.DeleteClient(ctx, org, credentials.ClientID(input.Id), member)
	switch {
	case errors.Is(err, credentials.ErrNotFound):
		httpx.WriteError(ctx, w, "ClientNotFound", "client not found", http.StatusNotFound)
	case errors.Is(err, credentials.ErrClientInUse):
		httpx.WriteError(
			ctx,
			w,
			"ClientInUse",
			"a connection uses this client",
			http.StatusConflict,
		)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("delete client: %w", err))
	}
}
