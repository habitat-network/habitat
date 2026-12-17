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
	_, ok = accessHolder(s, w, r, space, habitat_syntax.AccessRead, handlers.AccountMethods...)
	if !ok {
		return
	}
	access, err := habitat_syntax.ParseAccess(params.Access)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse access", err)
		return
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
