package pearserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// DeleteSpace implements com.atproto.space.deleteSpace.
func (p *PearServer) DeleteSpace(w http.ResponseWriter, r *http.Request) {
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
	_, ok = p.validator.Request(
		specAuth(r, authn.ValidatorMethodOAuth),
		authn.WithSpace(spaceURI, spacepolicy.ActionManage),
	).Validate(w, r)
	if !ok {
		return
	}
	err := p.deleteSpace(ctx, spaceURI)
	if errors.Is(err, spaces.ErrReservedSpace) {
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

// deleteSpace deletes a space. A group space goes through the group store,
// which also removes its index entry.
func (p *PearServer) deleteSpace(ctx context.Context, uri habitat_syntax.SpaceURI) error {
	current, err := p.spacesStore.GetSpacePolicy(ctx, uri)
	if err != nil {
		return err
	}
	if current.Type == spaces.PolicyAtgrp {
		return p.groups.DeleteSpace(ctx, uri)
	}
	return p.lifecycle.Delete(ctx, uri)
}
