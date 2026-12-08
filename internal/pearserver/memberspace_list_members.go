package pearserver

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacepolicy"
)

// ListMembers implements com.atproto.memberspace.listMembers. The member list
// is the authority's to see (0016, "Publishing to readers"); a space that
// publishes its members shows them to readers as records instead.
func (p *PearServer) ListMembers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoMemberspaceListMembersParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	_, ok = p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth),
		authn.WithSpace(spaceURI, spacepolicy.ActionManage),
	).Validate(w, r)
	if !ok {
		return
	}
	if !p.requireMemberspace(ctx, w, spaceURI) {
		return
	}
	entries, err := p.memberManager.ListMembers(ctx, spaceURI)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list members: %w", err))
		return
	}
	members := make([]comatproto.ComAtprotoMemberspaceDefsMember, len(entries))
	for i, entry := range entries {
		members[i] = comatproto.ComAtprotoMemberspaceDefsMember{
			Did: entry.DID.String(), Read: entry.Read, Write: entry.Write,
		}
	}
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusOK,
		comatproto.ComAtprotoMemberspaceListMembersOutput{Members: members},
	)
}
