package pearserver

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// CheckSpaceRelation implements network.habitat.relationship.checkSpaceRelation.
func (p *PearServer) CheckSpaceRelation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	subject, ok := httpx.ParseSpaceURIInput(ctx, w, q.Get("subject"), "subject")
	if !ok {
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, q.Get("space"), "space")
	if !ok {
		return
	}
	if _, ok = p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth),
		authn.WithSpaceRole(space, habitat_syntax.SpaceRoleReader),
	).Validate(w, r); !ok {
		return
	}
	subjectRole, err := parseSpaceRole(q.Get("subjectRole"))
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse subjectRole", err)
		return
	}
	relation, err := parseSpaceRole(q.Get("relation"))
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse relation", err)
		return
	}
	allowed, err := p.permStore.CheckSpaceRelationHasSpaceRole(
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
	httpx.WriteJSON(ctx, w,
		habitat.RelationshipCheckSpaceRelation_Output{Allowed: allowed})
}
