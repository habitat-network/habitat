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

// CheckSpaceRelation implements network.habitat.relationship.checkSpaceRelation.
func CheckSpaceRelation(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params habitat.NetworkHabitatRelationshipCheckSpaceRelationParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode query params", err)
		return
	}
	subject, ok := httpx.ParseSpaceURIInput(ctx, w, params.Subject, "subject")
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
	subjectRole, err := parseSpaceRole(params.SubjectRole)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse subjectRole", err)
		return
	}
	relation, err := parseSpaceRole(params.Relation)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse relation", err)
		return
	}
	allowed, err := s.PermStore.CheckSpaceRelationHasSpaceRole(
		ctx,
		subject,
		subjectRole,
		space,
		relation,
	)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check space relation: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK,
		habitat.NetworkHabitatRelationshipCheckSpaceRelationOutput{Allowed: allowed})

}
