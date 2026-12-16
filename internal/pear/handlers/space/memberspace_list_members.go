package space

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// ListMembers implements com.atproto.memberspace.listMembers. The member list
// is the authority's to see (0016, "Publishing to readers"); a space that
// publishes its members shows them to readers as records instead.
func ListMembers(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoMemberspaceListMembersParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if err := caller.ManageSpace(ctx, spaceURI, authn.ManageMembers); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if !requireMemberspace(s, ctx, w, spaceURI) {
		return
	}
	entries, err := s.MemberManager.ListMembers(ctx, spaceURI)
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
