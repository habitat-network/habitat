package relationship

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/services"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ListRelations implements network.habitat.relationship.listRelations.
func ListRelations(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params habitat.NetworkHabitatRelationshipListRelationsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode query params", err)
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	// A space credential is accepted alongside a user's own auth so a service
	// syncing the space (e.g. chalk resolving a doc's owner off an outbox
	// event, with no user session) can read its permission structure.
	if _, ok = accessHolder(
		s,
		w, r, space, habitat_syntax.AccessRead,
		authn.ValidatorMethodOAuth,
		authn.ValidatorMethodServiceAuth,
		authn.ValidatorMethodSpaceCredential,
	); !ok {
		return
	}
	if params.SubjectType != "" && params.SubjectType != "user" && params.SubjectType != "space" {
		httpx.WriteInvalidRequest(ctx, w, "invalid subjectType", nil)
		return
	}
	var filter habitat_syntax.Access
	if params.Access != "" {
		var err error
		if filter, err = habitat_syntax.ParseAccess(params.Access); err != nil {
			httpx.WriteInvalidRequest(ctx, w, "failed to parse access", err)
			return
		}
	}

	views := make([]any, 0)

	if params.SubjectType != "space" {
		userViews, err := listUserRelationViews(s, ctx, space, params.SubjectDid, filter)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("list user relations: %w", err))
			return
		}
		views = append(views, userViews...)
	}
	// subjectDid only filters userRelation records; a spaceRelation's subject
	// is a space, never a DID.
	if params.SubjectType != "user" && params.SubjectDid == "" {
		spaceViews, err := listSpaceRelationViews(s, ctx, space, filter)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("list space relations: %w", err))
			return
		}
		views = append(views, spaceViews...)
	}

	httpx.WriteJSON(
		ctx,
		w,
		http.StatusOK,
		habitat.NetworkHabitatRelationshipListRelationsOutput{Relations: views},
	)
}
