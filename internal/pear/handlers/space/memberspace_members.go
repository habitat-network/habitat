package space

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// maxMembersPerCall is the per-request limit on putMembers and removeMembers.
const maxMembersPerCall = 100

// PutMembers implements com.atproto.memberspace.putMembers: it adds members to
// a space with a memberspace policy.
//
// A member's read and write are stored separately. Write without read isn't
// meaningful (a writer can read what it writes), so it is refused.
func PutMembers(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoMemberspacePutMembersInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := authorizeMemberChange(s, w, r, input.Space)
	if !ok {
		return
	}
	if len(input.Members) > maxMembersPerCall {
		httpx.WriteInvalidRequest(ctx, w, "too many members", nil)
		return
	}
	entries := make([]memberspace.Entry, len(input.Members))
	for i, m := range input.Members {
		if m.Write && !m.Read {
			httpx.WriteInvalidRequest(ctx, w, "write access requires read access", nil)
			return
		}
		if entries[i].DID, ok = httpx.ParseDIDInput(ctx, w, m.Did, "did"); !ok {
			return
		}
		entries[i].Member = memberspace.Member{Read: m.Read, Write: m.Write}
	}
	err := s.MemberManager.PutMembers(ctx, spaceURI, entries)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("add members: %w", err))
	}
}

// RemoveMembers implements com.atproto.memberspace.removeMembers. DIDs that
// are not members are ignored.
func RemoveMembers(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoMemberspaceRemoveMembersInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := authorizeMemberChange(s, w, r, input.Space)
	if !ok {
		return
	}
	if len(input.Dids) > maxMembersPerCall {
		httpx.WriteInvalidRequest(ctx, w, "too many dids", nil)
		return
	}
	dids := make([]syntax.DID, len(input.Dids))
	for i, d := range input.Dids {
		if dids[i], ok = httpx.ParseDIDInput(ctx, w, d, "did"); !ok {
			return
		}
	}
	err := s.MemberManager.RemoveMembers(ctx, spaceURI, dids)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
	} else if errors.Is(err, manager.ErrCannotRemoveAuthority) {
		httpx.WriteInvalidRequest(ctx, w, "cannot remove org", err)
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("remove members: %w", err))
	}
}

// authorizeMemberChange checks the caller manages the space and that the space
// has a memberspace policy, answering PolicyMismatch when it does not.
func authorizeMemberChange(
	s *services.Services,
	w http.ResponseWriter,
	r *http.Request,
	space string,
) (habitat_syntax.SpaceURI, bool) {
	ctx := r.Context()
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, space, "space uri")
	if !ok {
		return "", false
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return "", false
	}
	if err := caller.ManageSpace(ctx, spaceURI, authn.ManageMembers); err != nil {
		handlers.Fail(w, r, err)
		return "", false
	}
	policy, err := s.SpacesStore.GetSpacePolicy(ctx, spaceURI)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return "", false
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get space policy: %w", err))
		return "", false
	}
	if policy.Type != spaces.PolicyMemberSpace {
		httpx.WriteError(
			ctx, w, "PolicyMismatch",
			"the space does not have a memberspace policy", http.StatusBadRequest,
		)
		return "", false
	}
	return spaceURI, true
}
