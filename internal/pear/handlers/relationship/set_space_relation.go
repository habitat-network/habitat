package relationship

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// SetSpaceRelation implements network.habitat.relationship.setSpaceRelation.
func SetSpaceRelation(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input habitat.NetworkHabitatRelationshipSetSpaceRelationInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode request body", err)
		return
	}
	subject, ok := httpx.ParseSpaceURIInput(ctx, w, input.Subject, "subject")
	if !ok {
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space")
	if !ok {
		return
	}
	caller, ok := roleHolder(
		s,
		w,
		r,
		space,
		habitat_syntax.SpaceRoleManager,
		handlers.AccountMethods...)
	if !ok {
		return
	}
	subjectRole, err := parseSpaceRole(input.SubjectRole)
	if err != nil {
		httpx.WriteError(ctx, w, "InvalidRelation", err.Error(), http.StatusBadRequest)
		return
	}
	role, err := parseSpaceRole(input.Relation)
	if err != nil {
		httpx.WriteError(ctx, w, "InvalidRelation", err.Error(), http.StatusBadRequest)
		return
	}
	isSubjectCurrentlyOwner, err := s.PermStore.CheckSpaceRelationHasSpaceRole(
		ctx,
		subject,
		subjectRole,
		space,
		habitat_syntax.SpaceRoleOwner,
	)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check subject is owner: %w", err))
		return
	}
	refusal := ownerChange(role, isSubjectCurrentlyOwner)
	if !authorizeOwnerChange(s, ctx, w, caller, space, refusal) {
		return
	}
	uri, err := s.PermStore.SetSpaceRoleRelation(ctx, subject, subjectRole, space, role)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("add space role relation: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK,
		habitat.NetworkHabitatRelationshipSetSpaceRelationOutput{Uri: uri.AtSpace().String()})

}
