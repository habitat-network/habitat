package pearserver

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ListRelations implements network.habitat.relationship.listRelations.
func (p *PearServer) ListRelations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	space, ok := httpx.ParseSpaceURIInput(ctx, w, q.Get("space"), "space uri")
	if !ok {
		return
	}
	// A space credential is accepted alongside a user's own auth so a service
	// syncing the space (e.g. chalk resolving a doc's owner off an outbox
	// event, with no user session) can read its permission structure.
	if _, ok = p.validator.Request(
		authn.WithMethods(
			authn.ValidatorMethodOAuth,
			authn.ValidatorMethodServiceAuth,
			authn.ValidatorMethodSpaceCredential,
		),
		authn.WithSpaceRole(space, habitat_syntax.SpaceRoleReader),
	).Validate(w, r); !ok {
		return
	}
	subjectType := q.Get("subjectType")
	if subjectType != "" && subjectType != "user" && subjectType != "space" {
		httpx.WriteInvalidRequest(ctx, w, "invalid subjectType", nil)
		return
	}

	views := make([]*habitat.RelationshipListRelations_Output_Relations_Elem, 0)

	if subjectType != "space" {
		userViews, err := p.listUserRelationViews(
			ctx,
			space,
			q.Get("subjectDid"),
			q.Get("relation"),
		)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("list user relations: %w", err))
			return
		}
		views = append(views, userViews...)
	}
	if subjectType != "user" {
		spaceViews, err := p.listSpaceRelationViews(
			ctx,
			space,
			q.Get("subjectDid"),
			q.Get("relation"),
		)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("list space relations: %w", err))
			return
		}
		views = append(views, spaceViews...)
	}

	httpx.WriteJSON(ctx, w, habitat.RelationshipListRelations_Output{Relations: views})
}
