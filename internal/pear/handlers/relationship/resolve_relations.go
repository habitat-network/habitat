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
	_, ok = roleHolder(s, w, r, space, habitat_syntax.SpaceRoleReader, handlers.AccountMethods...)
	if !ok {
		return
	}
	role, err := parseSpaceRole(params.Relation)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse relation", err)
		return
	}
	dids, err := s.PermStore.ListUserSubjects(ctx, space, role)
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
