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

// Owners of a listed connection.
const (
	ownerOrg    = "org"
	ownerMember = "member"
)

// ListConnections implements network.habitat.credential.listConnections:
// the org's connections, then the caller's own, without those of Private
// providers.
func ListConnections(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var params habitat.NetworkHabitatCredentialListConnectionsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(
		w, r, caller, org, "network.habitat.credential.listConnections",
	) {
		return
	}

	orgConns, err := s.Credentials.ListConnections(ctx, org, "")
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list org connections: %w", err))
		return
	}
	memberConns, err := s.Credentials.ListConnections(ctx, org, member)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list member connections: %w", err))
		return
	}
	out := []habitat.NetworkHabitatCredentialListConnectionsConnection{}
	for _, c := range append(orgConns, memberConns...) {
		if private(s, c.Provider) {
			continue
		}
		owner := ownerOrg
		if c.Member != "" {
			owner = ownerMember
		}
		out = append(out, habitat.NetworkHabitatCredentialListConnectionsConnection{
			Id:        string(c.ID),
			Provider:  string(c.Provider),
			Name:      c.Name,
			Account:   c.Account,
			Owner:     owner,
			Status:    string(c.Status),
			OwnClient: c.Client != "",
			Shared:    c.Shared,
		})
	}
	httpx.WriteJSON(ctx, w, http.StatusOK,
		habitat.NetworkHabitatCredentialListConnectionsOutput{Connections: out})
}

// private reports whether provider is registered and serves only pear's own
// gateways, so apps neither see nor remove its connections.
func private(s *services.Services, provider credentials.ProviderID) bool {
	p, ok := s.CredentialProviders.Get(provider)
	return ok && p.Private
}
