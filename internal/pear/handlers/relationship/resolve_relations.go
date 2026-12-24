package relationship

import (
	"context"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// mayReadRoles reports whether caller may be told who holds the roles that
// give access on space. That is written in their group's members space, so it
// takes reading that. An installed app may grant to any role on a space it
// creates, and would otherwise list the group's members by doing so.
func mayReadRoles(
	ctx context.Context,
	s *services.Services,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	access habitat_syntax.Access,
) (bool, error) {
	roles, err := s.AccessQueries.ListRoles(ctx, space, access)
	if err != nil {
		return false, err
	}
	for _, role := range roles {
		may, err := holdsAccess(
			ctx, caller, atgrp.MembersSpace(role.Group), habitat_syntax.AccessRead)
		if err != nil || !may {
			return false, err
		}
	}
	return true, nil
}

// ResolveRelations implements network.habitat.relationship.resolveRelations.
func ResolveRelations(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params habitat.NetworkHabitatRelationshipResolveRelationsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode query params", err)
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space")
	if !ok {
		return
	}
	caller, ok := accessHolder(
		s, w, r, space, habitat_syntax.AccessRead, handlers.AccountMethods...)
	if !ok {
		return
	}
	access, err := habitat_syntax.ParseAccess(params.Access)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse access", err)
		return
	}
	if isInstalled(caller) {
		may, err := mayReadRoles(ctx, s, caller, space, access)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("check roles: %w", err))
			return
		}
		if !may {
			handlers.Fail(w, r, authn.ErrSessionRefused)
			return
		}
	}
	dids, err := s.AccessQueries.ListSubjects(ctx, space, access)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list subjects: %w", err))
		return
	}
	out := make([]string, len(dids))
	for i, did := range dids {
		out[i] = did.String()
	}
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusOK,
		habitat.NetworkHabitatRelationshipResolveRelationsOutput{Dids: out},
	)
}
