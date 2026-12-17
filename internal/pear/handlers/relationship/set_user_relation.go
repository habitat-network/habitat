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

// SetUserRelation implements network.habitat.relationship.setUserRelation.
func SetUserRelation(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input habitat.NetworkHabitatRelationshipSetUserRelationInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode request body", err)
		return
	}
	subject, ok := httpx.ParseDIDInput(ctx, w, input.Subject, "subject")
	if !ok {
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space")
	if !ok {
		return
	}
	caller, ok := accessHolder(
		s,
		w,
		r,
		space,
		habitat_syntax.AccessManageUpdate,
		handlers.AccountMethods...)
	if !ok {
		return
	}
	access, err := habitat_syntax.ParseAccessList(input.Access)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse access", err)
		return
	}
	isSubjectCurrentlyOwner, err := s.AccessQueries.Check(
		ctx, subject, habitat_syntax.AccessManageDelete, space,
	)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check subject is owner: %w", err))
		return
	}
	refusal := ownerChange(access, isSubjectCurrentlyOwner)
	if !authorizeOwnerChange(s, ctx, w, caller, space, refusal) {
		return
	}
	uri, err := s.Relations.SetUserRelation(ctx, space, subject, access)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("add user relation: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK,
		habitat.NetworkHabitatRelationshipSetUserRelationOutput{Uri: uri.AtSpace().String()})

}
