package relationship

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// DeleteRelation implements network.habitat.relationship.deleteRelation.
func DeleteRelation(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input habitat.NetworkHabitatRelationshipDeleteRelationInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode request body", err)
		return
	}
	uri, err := habitat_syntax.ParseSpaceRecordURI(input.Uri)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse uri", err)
		return
	}
	caller, ok := accessHolder(
		s,
		w,
		r,
		uri.SpaceURI(),
		habitat_syntax.AccessManageUpdate,
		handlers.AccountMethods...)
	if !ok {
		return
	}
	// Ownership is the owners' to take away, as it is theirs to grant.
	space := uri.SpaceURI()
	record, err := s.SpacesStore.GetRecord(
		ctx, space, space.SpaceAuthority(), uri.Collection(), uri.Rkey(),
	)
	if errors.Is(err, spaces.ErrRecordNotFound) || errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteError(ctx, w, "RelationNotFound", "", http.StatusBadRequest)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get relation: %w", err))
		return
	}
	refusal := ""
	if grant, ok := relationspace.ParseRelation(uri.Collection(), record.Value); ok &&
		slices.Contains(grant.Access, habitat_syntax.AccessManageDelete) {
		refusal = "caller must be owner to remove an owner"
	}
	if !authorizeOwnerChange(s, ctx, w, caller, space, refusal) {
		return
	}
	err = s.Relations.DeleteRelation(ctx, uri)
	if errors.Is(err, relationspace.ErrRelationNotFound) {
		slog.WarnContext(ctx, "relation not found", "err", err)
		httpx.WriteError(ctx, w, "RelationNotFound", "", http.StatusBadRequest)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("delete relation: %w", err))
		return
	}
}
