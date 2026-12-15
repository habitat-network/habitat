package pearserver

import (
	"context"
	"errors"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/scope"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	listBridgeSpacesMethod   = syntax.NSID("network.habitat.bridge.listSpaces")
	defaultListBridgeSpaces  = 50
	maxListBridgeSpacesLimit = 100
)

// ListBridgeSpaces implements network.habitat.bridge.listSpaces: the bridged
// spaces of a group that the caller can read.
//
// It answers only for the caller: the member is the account the token was
// issued to, never a parameter. The caller must be a member whose roles grant
// the method, and only for a token with that account's own reach: a space
// credential reads one space and a group session acts for the group, so both
// are refused. A space the token's scope does not cover is not listed, and
// every space listed passed the enforcer for the caller in this request.
//
// A page may hold fewer spaces than asked for, or none, while a cursor is
// still returned: the host checks a bounded number of candidates a page.
// A client keeps paging until no cursor is returned.
func (p *PearServer) ListBridgeSpaces(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if p.bridgeDiscovery == nil {
		httpx.WriteNotSupported(ctx, w, "this host does not run bridges")
		return
	}
	var params habitat.NetworkHabitatBridgeListSpacesParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	group, ok := httpx.ParseDIDInput(ctx, w, params.Group, "group")
	if !ok {
		return
	}
	filter := bridge.ListFilter{Connection: bridge.ConnectionID(params.Connection)}
	if params.SpaceType != "" {
		spaceType, ok := httpx.ParseNSIDInput(ctx, w, params.SpaceType, "spaceType")
		if !ok {
			return
		}
		filter.SpaceType = spaceType
	}
	limit := int(params.Limit)
	switch {
	case limit == 0:
		limit = defaultListBridgeSpaces
	case limit < 1 || limit > maxListBridgeSpacesLimit:
		httpx.WriteInvalidRequest(ctx, w, "limit must be between 1 and 100", nil)
		return
	}

	caller, err := p.authn.Authenticate(
		r, authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth,
	)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	grant, err := caller.Reads(ctx)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	if grant.Space != "" || grant.Reader == "" || grant.Reader == group {
		httpx.WriteInvalidRequest(ctx, w, "listSpaces lists a member's own access", nil)
		return
	}
	// Whoever is not a member, or whose roles do not grant the method, gets
	// the answer a group that does not exist gets.
	if !p.requireGroupMethod(w, r, caller, group, listBridgeSpacesMethod) {
		return
	}

	allow := func(ctx context.Context, space habitat_syntax.SpaceURI) (bool, error) {
		access, err := grant.Limit.ReadAccess(ctx, space)
		return access == scope.ReadAll, err
	}
	found, next, err := p.bridgeDiscovery.List(
		ctx, group, grant.Reader, filter, allow, params.Cursor, limit,
	)
	switch {
	case errors.Is(err, bridge.ErrInvalidCursor):
		httpx.WriteError(ctx, w, "InvalidCursor", "the cursor is not one this method returned",
			http.StatusBadRequest)
		return
	case errors.Is(err, bridge.ErrNotMember):
		// Left the group since the method check, or the group's own account.
		httpx.WriteUnauthorized(
			ctx, w, "caller's roles do not grant "+listBridgeSpacesMethod.String(), err,
		)
		return
	case errors.Is(err, bridge.ErrTooManyRoles):
		httpx.WriteError(ctx, w, "TooManyRoles",
			"the caller holds too many roles to list spaces", http.StatusBadRequest)
		return
	case err != nil:
		httpx.WriteServerError(ctx, w, err)
		return
	}

	out := habitat.NetworkHabitatBridgeListSpacesOutput{
		Cursor: next,
		Spaces: make([]habitat.NetworkHabitatBridgeListSpacesSpace, len(found)),
	}
	for i, f := range found {
		out.Spaces[i] = habitat.NetworkHabitatBridgeListSpacesSpace{
			Space:      f.Space.Space.String(),
			SpaceType:  f.Space.Space.SpaceType().String(),
			Connection: string(f.Space.Connection),
			Source:     f.Source,
			Name:       f.Space.Name,
			Url:        f.Space.URL,
		}
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, out)
}
