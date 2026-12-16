package relationship

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ResolveSpaces implements network.habitat.relationship.resolveSpaces.
func ResolveSpaces(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params habitat.NetworkHabitatRelationshipResolveSpacesParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode query params", err)
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space")
	if !ok {
		return
	}
	caller, ok := roleHolder(
		s,
		w,
		r,
		space,
		habitat_syntax.SpaceRoleReader,
		handlers.AccountMethods...)
	if !ok {
		return
	}
	role := habitat_syntax.SpaceRoleReader
	if params.Relation != "" {
		var err error
		role, err = parseSpaceRole(params.Relation)
		if err != nil {
			httpx.WriteInvalidRequest(ctx, w, "failed to parse relation", err)
			return
		}
	}
	inheriting, err := s.PermStore.ListInheritingSpaces(ctx, space, role)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("resolve spaces: %w", err))
		return
	}
	// Only return spaces the caller is allowed to read.
	out := make([]string, 0, len(inheriting))
	for _, space := range inheriting {
		readable, err := holdsRole(ctx, caller, space, habitat_syntax.SpaceRoleReader)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("check read permission: %w", err))
			return
		}
		if readable {
			out = append(out, space.AtSpace().String())
		}
	}
	httpx.WriteJSON(
		ctx,
		w, http.StatusOK,

		habitat.NetworkHabitatRelationshipResolveSpacesOutput{Spaces: out})

}
