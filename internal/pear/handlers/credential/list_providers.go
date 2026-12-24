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
		connect, available, err := connectOption(
			s.Credentials.MemberConnectOptionFor(ctx, org, p.ID),
		)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("member connect option of %s: %w", p.ID, err))
			return
		}
		orgConnect, orgAvailable, err := connectOption(
			s.Credentials.ConnectOptionFor(ctx, org, p.ID),
		)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("org connect option of %s: %w", p.ID, err))
			return
		}
		out = append(out, habitat.NetworkHabitatCredentialListProvidersProvider{
			Id:           string(p.ID),
			Name:         p.Name,
			Connect:      connect,
			Mcp:          p.MCPURL != "",
			Available:    available,
			OrgConnect:   orgConnect,
			OrgAvailable: orgAvailable,
		})
	}
	httpx.WriteJSON(ctx, w, http.StatusOK,
		habitat.NetworkHabitatCredentialListProvidersOutput{Providers: out})
}

// connectOption turns a store answer into the wire's connect and available
// fields: a provider with no client to connect through is listed, but not
// available.
func connectOption(opt credentials.ConnectOption, err error) (string, bool, error) {
	switch {
	case errors.Is(err, credentials.ErrNoClient):
		return string(credentials.ConnectRedirect), false, nil
	case err != nil:
		return "", false, err
	}
	return string(opt.Kind), true, nil
}
