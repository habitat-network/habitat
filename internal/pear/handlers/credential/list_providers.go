package credential

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// ListProviders implements network.habitat.credential.listProviders: every
// provider that is not Private.
func ListProviders(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var params habitat.NetworkHabitatCredentialListProvidersParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(
		w, r, caller, org, "network.habitat.credential.listProviders",
	) {
		return
	}

	out := []habitat.NetworkHabitatCredentialListProvidersProvider{}
	for _, p := range s.CredentialProviders.All() {
		if p.Private {
			continue
		}
		connect := string(credentials.ConnectForm)
		available := true
		if p.Redirect != nil {
			connect = string(credentials.ConnectRedirect)
			_, err := s.Credentials.ConnectOptionFor(ctx, org, p.ID)
			switch {
			case errors.Is(err, credentials.ErrNoClient):
				available = false
			case err != nil:
				httpx.WriteServerError(ctx, w, fmt.Errorf("connect option of %s: %w", p.ID, err))
				return
			}
		}
		out = append(out, habitat.NetworkHabitatCredentialListProvidersProvider{
			Id:        string(p.ID),
			Name:      p.Name,
			Connect:   connect,
			Mcp:       p.MCPURL != "",
			Available: available,
		})
	}
	httpx.WriteJSON(ctx, w, http.StatusOK,
		habitat.NetworkHabitatCredentialListProvidersOutput{Providers: out})
}
