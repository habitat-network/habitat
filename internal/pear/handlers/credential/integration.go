// Package credential serves network.habitat.credential.*. An app acting as
// a group, through the group's OAuth session, uses the group's connections
// that its credential: scopes and its authorizer's current roles allow,
// without ever seeing a secret (use.go). Members whose roles manage a
// provider save the group's own app at that provider (this file), through
// their PDS by service auth. Connections themselves are made at consent.
package credential

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/fxamacker/cbor/v2"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/scope"
)

// manages reports whether member's roles in org hold manage for provider.
func manages(
	ctx context.Context, s *services.Services, org, member syntax.DID, provider credentials.ProviderID,
) (bool, error) {
	return s.Groups.AllowsCredential(ctx, org, member, string(provider), "", scope.CredentialManage)
}

// PutIntegration implements network.habitat.credential.putIntegration. The
// secrets become the integration secret as providers read it: a CBOR map
// from the secrets' names to their values.
func PutIntegration(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatCredentialPutIntegrationInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	provider := credentials.ProviderID(input.Provider)
	switch ok, err := manages(ctx, s, org, member, provider); {
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("check manage: %w", err))
		return
	case !ok:
		handlers.AnnotateAuthz(ctx, org, "credential:"+input.Provider+"?action=manage", false)
		httpx.WriteUnauthorized(ctx, w, "caller's roles do not manage "+input.Provider, nil)
		return
	}
	var secret credentials.IntegrationSecret
	if len(input.Secrets) > 0 {
		m := make(map[string]string, len(input.Secrets))
		for _, f := range input.Secrets {
			m[f.Name] = f.Value
		}
		b, err := cbor.Marshal(m)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("encode integration secret: %w", err))
			return
		}
		secret = b
	}
	in, err := s.Credentials.PutIntegration(ctx, org, credentials.NewIntegration{
		Provider: provider,
		Name:     input.Name,
		ClientID: input.ClientId,
		Secret:   secret,
		Actor:    member,
	})
	if err != nil {
		// An unknown provider, a name another provider's integration has, or
		// a change that would move existing connections to other hosts.
		httpx.WriteInvalidRequest(ctx, w, "put integration", err)
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatCredentialPutIntegrationOutput{
		Integration: integrationToAPI(in),
	})
}

// ListIntegrations implements network.habitat.credential.listIntegrations:
// the group's apps at the providers the caller manages.
func ListIntegrations(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, member, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, r.URL.Query().Get("org"), "org")
	if !ok {
		return
	}
	ins, err := s.Credentials.ListIntegrations(ctx, org)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list integrations: %w", err))
		return
	}
	out := habitat.NetworkHabitatCredentialListIntegrationsOutput{
		Integrations: make([]habitat.NetworkHabitatCredentialDefsIntegration, 0, len(ins)),
	}
	// Only the providers member manages.
	for _, in := range ins {
		ok, err := manages(ctx, s, org, member, in.Provider)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("check manage: %w", err))
			return
		}
		if ok {
			out.Integrations = append(out.Integrations, integrationToAPI(in))
		}
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, out)
}

func integrationToAPI(in credentials.Integration) habitat.NetworkHabitatCredentialDefsIntegration {
	return habitat.NetworkHabitatCredentialDefsIntegration{
		Id:        string(in.ID),
		Provider:  string(in.Provider),
		Name:      in.Name,
		ClientId:  in.ClientID,
		HasSecret: in.HasSecret,
	}
}
