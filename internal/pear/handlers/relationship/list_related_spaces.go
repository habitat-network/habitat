package relationship

import (
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ListRelatedSpaces implements network.habitat.relationship.listRelatedSpaces.
func ListRelatedSpaces(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, err := s.Authenticator.Authenticate(r, handlers.AccountMethods...)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if _, ok := caller.Subject(); !ok {
		// An installed app that is paused or removed is refused, rather than
		// answered with no spaces.
		if _, err := caller.Reads(ctx); err != nil {
			handlers.Fail(w, r, err)
			return
		}
	}
	var params habitat.NetworkHabitatRelationshipListRelatedSpacesParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to decode query params", err)
		return
	}
	did, ok := httpx.ParseDIDInput(ctx, w, params.Did, "did")
	if !ok {
		return
	}
	access, err := habitat_syntax.ParseAccess(params.Access)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse access", err)
		return
	}
	var filterType *syntax.NSID
	if params.SpaceType != "" {
		t, ok := httpx.ParseNSIDInput(ctx, w, params.SpaceType, "type filter")
		if !ok {
			return
		}
		filterType = &t
	}
	spaceURIs, err := s.AccessQueries.ListSpaces(ctx, did, access, filterType)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list objects: %w", err))
		return
	}
	// Only return spaces the caller is allowed to read.
	out := make([]string, 0, len(spaceURIs))
	for _, space := range spaceURIs {
		readable, err := holdsAccess(ctx, caller, space, habitat_syntax.AccessRead)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("check read permission: %w", err))
			return
		}
		if readable {
			out = append(out, space.AtSpace().String())
		}
	}
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusOK,
		habitat.NetworkHabitatRelationshipListRelatedSpacesOutput{Spaces: out},
	)
}
