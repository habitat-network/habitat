package relationship

import (
	"context"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// readsAll reports whether caller may read every one of spaces.
func readsAll(
	ctx context.Context,
	caller authn.Caller,
	spaces []habitat_syntax.SpaceURI,
) (bool, error) {
	for _, space := range spaces {
		reads, err := holdsAccess(ctx, caller, space, habitat_syntax.AccessRead)
		if err != nil || !reads {
			return false, err
		}
	}
	return true, nil
}

// ResolveRelations implements network.habitat.relationship.resolveRelations.
func ResolveRelations(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params habitat.NetworkHabitatRelationshipResolveRelationsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode query params", err)
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space")
	if !ok {
		return
	}
	caller, ok := accessHolder(
		s, w, r, space, habitat_syntax.AccessRead, handlers.AccountMethods...)
	if !ok {
		return
	}
	access, err := habitat_syntax.ParseAccess(params.Access)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse access", err)
		return
	}
	subjects, err := s.AccessQueries.ListSubjects(ctx, space, access)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list subjects: %w", err))
		return
	}
	// An installed app is told who holds access only as far as it may now read
	// every space that says so. A relation can name one it never could read,
	// or one it no longer can, and a role's holders are in the members space.
	if handlers.IsInstalled(caller) {
		reads, err := readsAll(ctx, caller, subjects.Sources)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("check subjects' spaces: %w", err))
			return
		}
		if !reads {
			handlers.Fail(w, r, authn.ErrSessionRefused)
			return
		}
	}
	out := make([]string, len(subjects.Users))
	for i, did := range subjects.Users {
		out[i] = did.String()
	}
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusOK,
		habitat.NetworkHabitatRelationshipResolveRelationsOutput{Dids: out},
	)
}
