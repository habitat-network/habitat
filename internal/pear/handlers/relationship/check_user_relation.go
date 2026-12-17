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

// CheckUserRelation implements network.habitat.relationship.checkUserRelation.
func CheckUserRelation(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params habitat.NetworkHabitatRelationshipCheckUserRelationParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode query params", err)
		return
	}
	subject, ok := httpx.ParseDIDInput(ctx, w, params.Subject, "subject")
	if !ok {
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
	allowed, err := s.PermStore.CheckUserHasSpaceRole(ctx, subject, space, role)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check user relation: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK,
		habitat.NetworkHabitatRelationshipCheckUserRelationOutput{Allowed: allowed})

}
