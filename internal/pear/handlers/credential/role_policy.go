// Package credential serves the methods that configure which credentials a
// group's roles may grant to apps.
package credential

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/gorilla/schema"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/scope"
)

// decoder decodes query parameters into lexicon param structs.
var decoder = schema.NewDecoder()

// PutRolePolicy implements network.habitat.credential.putRolePolicy.
func PutRolePolicy(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	// Permissions is a pointer so that a body without it is refused rather
	// than read as an empty policy, which would revoke every credential.
	var input struct {
		habitat.NetworkHabitatCredentialPutRolePolicyInput
		Permissions *[]string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if input.Role == "" || input.Permissions == nil {
		httpx.WriteInvalidRequest(ctx, w, "missing required fields", nil)
		return
	}
	permissions := *input.Permissions
	if !handlers.RequireGroupMethod(
		w, r, caller, org, "network.habitat.credential.putRolePolicy",
	) {
		return
	}

	// Not a store concern: only the handler has the registry at hand.
	if err := checkProviders(s.Credentials, org, permissions); err != nil {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), nil)
		return
	}

	err := s.Groups.PutCredentialRolePolicy(ctx, org, input.Role, permissions)
	switch {
	case errors.Is(err, atgrp.ErrRoleNotFound):
		httpx.WriteError(ctx, w, "NotFound", "role not found", http.StatusBadRequest)
	case errors.Is(err, atgrp.ErrNotCredentialPermission), errors.Is(err, atgrp.ErrInvalidRecord):
		httpx.WriteInvalidRequest(ctx, w, err.Error(), nil)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("put credential role policy: %w", err))
	}
}

// checkProviders refuses a credential permission whose provider is neither *
// nor a provider apps may request: one that is not registered, or one, such
// as mcp, that is registered but never granted to apps. Entries that are not credential:
// permissions are left for the store to refuse.
func checkProviders(creds *credentials.Store, org syntax.DID, permissions []string) error {
	for _, raw := range permissions {
		parsed, err := scope.Parse(raw, org)
		if err != nil {
			continue
		}
		for _, p := range parsed {
			c, ok := p.(scope.Credential)
			if !ok || c.Provider == scope.Any {
				continue
			}
			if !creds.Requestable(credentials.ProviderID(c.Provider)) {
				return fmt.Errorf("credential provider %q cannot be granted to apps", c.Provider)
			}
		}
	}
	return nil
}

// DeleteRolePolicy implements network.habitat.credential.deleteRolePolicy. A
// role with no policy, or no role at all, is not an error.
//
// Deleting the admin role's policy is not durable: a later builtin-methods
// migration (atgrp's GrantBuiltinMethods) seeds it again when none is stored.
// Putting an empty permissions list opts the admin role out for good.
func DeleteRolePolicy(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var input habitat.NetworkHabitatCredentialDeleteRolePolicyInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	if input.Role == "" {
		httpx.WriteInvalidRequest(ctx, w, "missing required fields", nil)
		return
	}
	if !handlers.RequireGroupMethod(
		w, r, caller, org, "network.habitat.credential.deleteRolePolicy",
	) {
		return
	}

	if err := s.Groups.DeleteCredentialRolePolicy(ctx, org, input.Role); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("delete credential role policy: %w", err))
	}
}

// ListRolePolicies implements network.habitat.credential.listRolePolicies.
func ListRolePolicies(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}

	var params habitat.NetworkHabitatCredentialListRolePoliciesParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(
		w, r, caller, org, "network.habitat.credential.listRolePolicies",
	) {
		return
	}

	policies, err := s.Groups.ListCredentialRolePolicies(ctx, org)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list credential role policies: %w", err))
		return
	}
	out := make([]habitat.NetworkHabitatCredentialListRolePoliciesRolePolicy, 0, len(policies))
	for role, permissions := range policies {
		out = append(out, habitat.NetworkHabitatCredentialListRolePoliciesRolePolicy{
			Role: role, Permissions: permissions,
		})
	}
	slices.SortFunc(out, func(a, b habitat.NetworkHabitatCredentialListRolePoliciesRolePolicy) int {
		return strings.Compare(a.Role, b.Role)
	})
	httpx.WriteJSON(
		ctx, w, http.StatusOK,
		habitat.NetworkHabitatCredentialListRolePoliciesOutput{Policies: out},
	)
}
