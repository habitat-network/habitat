package pearserver

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// CheckUserRelation implements network.habitat.relationship.checkUserRelation.
func (p *PearServer) CheckUserRelation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params habitat.NetworkHabitatRelationshipCheckUserRelationParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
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
	_, ok = p.roleHolder(w, r, space, habitat_syntax.SpaceRoleReader, accountMethods...)
	if !ok {
		return
	}
	role, err := parseSpaceRole(params.Relation)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse relation", err)
		return
	}
	allowed, err := p.permStore.CheckUserHasSpaceRole(ctx, subject, space, role)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check user relation: %w", err))
		return
	}
	// A bridged space's tuples do not know that its connection is suspended
	// or that subject left the group: the gate does.
	if allowed && habitat_syntax.IsBridgeSpaceType(space.SpaceType()) {
		gated, err := p.enforcer.Gated(ctx, space, subject)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("check user relation: %w", err))
			return
		}
		allowed = !gated
	}
	httpx.WriteJSON(ctx, w, http.StatusOK,
		habitat.NetworkHabitatRelationshipCheckUserRelationOutput{Allowed: allowed})

}
