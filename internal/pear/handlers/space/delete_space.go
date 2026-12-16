package space

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// DeleteSpace implements com.atproto.space.deleteSpace.
func DeleteSpace(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpaceDeleteSpaceInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if err := caller.ManageSpace(ctx, spaceURI, authn.ManageDelete); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	err = deleteSpace(s, ctx, caller, spaceURI)
	if errors.Is(err, spaces.ErrReservedSpace) || errors.Is(err, atgrp.ErrWriteForbidden) {
		httpx.WriteError(ctx, w, "NotAuthorized", err.Error(), http.StatusForbidden)
		return
	}
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(r.Context(), w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("delete space: %w", err))
		return
	}
}

// deleteSpace deletes a space. A group space is deleted as the group by a
// session whose authorizer's live roles allow it, through the group store,
// which also removes its index entry.
func deleteSpace(
	s *services.Services,
	ctx context.Context,
	caller authn.Caller,
	uri habitat_syntax.SpaceURI,
) error {
	current, err := s.SpacesStore.GetSpacePolicy(ctx, uri)
	if err != nil {
		return err
	}
	if current.Type == spaces.PolicyAtgrp {
		// Only a group session deletes a group's space: any other caller
		// names no authorizer, which the store refuses.
		session, _ := caller.AsGroupSession()
		return s.Groups.DeleteSpaceAs(ctx, uri, session.Authorizer, session.Scopes)
	}
	return s.SpaceLifecycle.Delete(ctx, uri)
}
