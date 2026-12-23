package space

import (
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// ListSpaces implements com.atproto.space.listSpaces: the spaces the calling
// account has written to. The token's scopes deliberately do not narrow the
// list. It names spaces without reading them, and clients find their groups
// with it holding no scope to read every space it lists.
func ListSpaces(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	did, ok := handlers.CallerAccount(s, w, r, authn.ValidatorMethodOAuth)
	if !ok {
		return
	}
	var params comatproto.ComAtprotoSpaceListSpacesParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	owner, spaceType := params.SpaceDid, params.SpaceType
	var filterOwner *syntax.DID
	if owner != "" {
		ownerDid, ok := httpx.ParseDIDInput(ctx, w, owner, "spaceDid")
		if !ok {
			return
		}
		filterOwner = &ownerDid
	}
	var filterType *syntax.NSID
	if spaceType != "" {
		t, ok := httpx.ParseNSIDInput(ctx, w, spaceType, "type filter")
		if !ok {
			return
		}
		filterType = &t
	}
	spaces, err := s.SpacesStore.ListSpaces(
		ctx,
		did,
		filterOwner,
		filterType,
	)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list spaces: %w", err))
		return
	}
	views := make([]comatproto.ComAtprotoSpaceListSpacesSpaceView, len(spaces))
	for i, uri := range spaces {
		views[i] = comatproto.ComAtprotoSpaceListSpacesSpaceView{Space: uri.AtSpace().String()}
	}
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusOK,
		comatproto.ComAtprotoSpaceListSpacesOutput{Spaces: views},
	)
}
