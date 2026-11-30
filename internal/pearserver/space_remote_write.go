package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// hostedElsewhere reports whether space belongs to an authority on another
// host. Its repos are kept here for the account that authored them, and the
// authority is notified, because the space's own policy isn't known locally.
// A space this host should have but doesn't reports false, so the caller's
// ordinary path answers SpaceNotFound.
func (p *PearServer) hostedElsewhere(
	w http.ResponseWriter,
	r *http.Request,
	space habitat_syntax.SpaceURI,
) (remote, ok bool) {
	remote, err := p.spacesStore.HostedElsewhere(r.Context(), space)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		return false, true
	} else if err != nil {
		httpx.WriteServerError(r.Context(), w, fmt.Errorf("check space host: %w", err))
		return false, false
	}
	return remote, true
}

// checkRemoteWrites limits what a local account may write into a space hosted
// elsewhere. Habitat can't see that space's policy, so it accepts only the
// protocol's open inbox: invites, which anyone may write into another
// account's org.atgrp.inbox space.
func checkRemoteWrites(space habitat_syntax.SpaceURI, writes []spaces.Write) error {
	if space.SpaceType() != atgrp.InboxSpaceType {
		return fmt.Errorf("only %s spaces can be written from here", atgrp.InboxSpaceType)
	}
	for _, write := range writes {
		if write.Collection != atgrp.InviteCollection {
			return fmt.Errorf("only %s records can be written to an inbox", atgrp.InviteCollection)
		}
	}
	return nil
}

// applyRemoteWrites writes to subject's own repo in a space hosted elsewhere
// and answers any failure on w.
func (p *PearServer) applyRemoteWrites(
	w http.ResponseWriter,
	r *http.Request,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []spaces.Write,
) ([]spaces.WriteResult, bool) {
	ctx := r.Context()
	if err := checkRemoteWrites(space, writes); err != nil {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return nil, false
	}
	results, err := p.spacesStore.ApplyRemoteWrites(ctx, space, repo, writes)
	switch {
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteSpaceNotFound(ctx, w, err)
	case errors.Is(err, spaces.ErrRecordNotFound):
		httpx.WriteRecordNotFound(ctx, w, err)
	case errors.Is(err, spaces.ErrRecordAlreadyExists):
		httpx.WriteRecordAlreadyExists(ctx, w, err)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("apply remote writes: %w", err))
	default:
		return results, true
	}
	return nil, false
}

// putRemoteRecord is putRecord (or createRecord) for a space hosted elsewhere.
func (p *PearServer) putRemoteRecord(
	w http.ResponseWriter,
	r *http.Request,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	create bool,
	value spaces.MarshaledRecord,
) {
	ctx := r.Context()
	action := spaces.WriteCreate
	if !create && rkey != "" {
		_, err := p.spacesStore.GetRecord(ctx, space, repo, collection, rkey)
		if err == nil {
			action = spaces.WriteUpdate
		} else if !errors.Is(err, spaces.ErrRecordNotFound) {
			httpx.WriteServerError(ctx, w, fmt.Errorf("get record: %w", err))
			return
		}
	}
	results, ok := p.applyRemoteWrites(w, r, space, repo, []spaces.Write{{
		Action: action, Collection: collection, Rkey: rkey, Value: value,
	}})
	if !ok {
		return
	}
	httpx.WriteJSON(ctx, w, habitat.NetworkHabitatSpacePutRecordOutput{
		Uri: results[0].URI.AtSpace().String(),
		Cid: results[0].Cid.String(),
	})
}
