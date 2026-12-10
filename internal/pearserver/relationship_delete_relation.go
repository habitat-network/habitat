package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// DeleteRelation implements network.habitat.relationship.deleteRelation.
func (p *PearServer) DeleteRelation(w http.ResponseWriter, r *http.Request) {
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
	caller, ok := p.roleHolder(
		w,
		r,
		uri.SpaceURI(),
		habitat_syntax.SpaceRoleManager,
		accountMethods...)
	if !ok {
		return
	}
	// Ownership is the owners' to take away, as it is theirs to grant.
	space := uri.SpaceURI()
	record, err := p.spacesStore.GetRecord(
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
	if relation, _ := record.Value["relation"].(string); relation ==
		string(habitat_syntax.SpaceRoleOwner) {
		refusal = "caller must be owner to remove an owner"
	}
	if !p.authorizeOwnerChange(ctx, w, caller, space, refusal) {
		return
	}
	err = p.permStore.DeleteRelation(ctx, uri)
	if errors.Is(err, perms.ErrRelationNotFound) {
		slog.WarnContext(ctx, "relation not found", "err", err)
		httpx.WriteError(ctx, w, "RelationNotFound", "", http.StatusBadRequest)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("delete relation: %w", err))
		return
	}
}
