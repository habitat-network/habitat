package pearserver

import (
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func (p *PearServer) ListSpaces(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, err := p.authn.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	did, ok := caller.Subject()
	if !ok {
		p.fail(w, r, authn.ErrNoCredential)
		return
	}
	// A group session is the group, which writes every bridged space and
	// its identity space. Listing those would tell any app holding the
	// session which sources the group connected and how many rooms each
	// has, so a session sees only the group's ordinary spaces.
	_, hideHostSpaces := caller.AsGroupSession()
	var params comatproto.ComAtprotoSpaceListSpacesParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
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
	var spaces []habitat_syntax.SpaceURI
	switch {
	case hideHostSpaces && filterType != nil && isHostSpaceType(*filterType):
		// Nothing a session may list has this type.
	case hideHostSpaces && filterType == nil:
		spaces, err = p.spacesStore.ListSpacesExcept(
			ctx,
			did,
			filterOwner,
			habitat_syntax.BridgeSpaceTypePrefix,
			habitat_syntax.IdentitySpaceType,
		)
	default:
		spaces, err = p.spacesStore.ListSpaces(ctx, did, filterOwner, filterType)
	}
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

// isHostSpaceType reports whether spaces of spaceType are written by the
// host alone and hidden from a group session's listing.
func isHostSpaceType(spaceType syntax.NSID) bool {
	return habitat_syntax.IsBridgeSpaceType(spaceType) ||
		spaceType == habitat_syntax.IdentitySpaceType
}
