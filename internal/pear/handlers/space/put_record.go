package space

import (
	"encoding/json"
	"errors"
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

// PutRecord implements com.atproto.space.putRecord: it creates or replaces a record. An
// omitted rkey gets a generated TID.
func PutRecord(s *services.Services, w http.ResponseWriter, r *http.Request) {
	writeRecord(s, w, r, false /* create */)
}

// CreateRecord implements com.atproto.space.createRecord: like PutRecord, but
// an existing record at the given rkey is an error rather than replaced.
func CreateRecord(s *services.Services, w http.ResponseWriter, r *http.Request) {
	writeRecord(s, w, r, true /* create */)
}

// writeRecord writes the record in the request body, refusing to replace an
// existing one when create is set. createRecord's input is putRecord's
// without swapRecord, so one decoder serves both.
func writeRecord(s *services.Services, w http.ResponseWriter, r *http.Request, create bool) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpacePutRecordInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	if input.Validate {
		httpx.WriteNotSupported(ctx, w, "validate is not yet supported")
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(r.Context(), w, input.Space, "space uri")
	if !ok {
		return
	}
	caller, repo, ok := repoWriter(s, w, r, input.Repo)
	if !ok {
		return
	}
	if err := caller.WriteRepo(ctx, spaceURI, repo); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	collection, ok := httpx.ParseNSIDInput(ctx, w, input.Collection, "collection")
	if !ok {
		return
	}
	if habitat_syntax.ReservedCollections.Contains(collection) {
		httpx.WriteInvalidRequest(ctx, w,
			"relationship tuples must be managed via network.habitat.relationship.* endpoints", nil)
		return
	}
	var rkey syntax.RecordKey
	if input.Rkey != "" {
		parsedRkey, err := syntax.ParseRecordKey(input.Rkey)
		if err != nil {
			httpx.WriteInvalidRequest(ctx, w, "invalid rkey", err)
			return
		}
		rkey = parsedRkey
	}
	value, ok := input.Record.(map[string]any)
	if !ok {
		httpx.WriteInvalidRequest(ctx, w, "record must be a JSON object", nil)
		return
	}
	recordBytes, err := spaces.MarshalRecord(value)
	if errors.Is(err, spaces.ErrInvalidRecord) {
		httpx.WriteInvalidRequest(ctx, w, fmt.Sprintf("invalid record: %v", err), err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("marshal record: %w", err))
		return
	}
	// A put is resolved to a create or an update inside the write itself, so
	// it never races another writer the way reading first would.
	action := spaces.WritePut
	if create {
		action = spaces.WriteCreate
	}
	results, ok := writeRecords(s, w, r, caller, spaceURI, repo, []spaces.Write{{
		Action: action, Collection: collection, Rkey: rkey, Value: recordBytes,
	}})
	if !ok {
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpacePutRecordOutput{
		Uri: results[0].URI.AtSpace().String(),
		Cid: results[0].Cid.String(),
	})

}
