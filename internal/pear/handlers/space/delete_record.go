package space

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func DeleteRecord(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpaceDeleteRecordInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	hosted, ok := hostedHere(s, w, r, spaceURI)
	if !ok {
		return
	}
	caller, repo, ok := repoWriter(s, w, r, input.Repo)
	if !ok {
		return
	}
	// An account deletes its own records whether or not the space still
	// lets it write.
	if err := caller.RemoveFromRepo(ctx, spaceURI, repo); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	collection, ok := httpx.ParseNSIDInput(ctx, w, input.Collection, "collection")
	if !ok {
		return
	}
	if habitat_syntax.ReservedCollections.Contains(collection) {
		httpx.WriteInvalidRequest(
			ctx,
			w,
			"relationship collections must be managed by network.habitat.relationship.* lexicons",
			nil,
		)
		return
	}
	writes := []spaces.Write{{
		Action: spaces.WriteDelete, Collection: collection, Rkey: syntax.RecordKey(input.Rkey),
	}}
	if !hosted {
		if _, ok := writeRecords(s, w, r, caller, spaceURI, repo, writes); !ok {
			return
		}
		httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpaceDeleteRecordOutput{})
		return
	}
	_, handled, ok := guardWrites(s, w, r, caller, spaceURI, repo, writes)
	if !ok {
		return
	}
	if handled {
		httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpaceDeleteRecordOutput{})
		return
	}
	if err := s.SpacesStore.DeleteRecord(ctx, spaceURI, repo, collection, input.Rkey); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("delete record: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpaceDeleteRecordOutput{})
}
