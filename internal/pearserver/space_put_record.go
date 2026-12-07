package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	comatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/recordwire"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

// PutRecord implements com.atproto.space.putRecord: it creates or replaces a record. An
// omitted rkey gets a generated TID.
func (p *PearServer) PutRecord(w http.ResponseWriter, r *http.Request) {
	p.writeRecord(w, r, false /* create */)
}

// CreateRecord implements com.atproto.space.createRecord: like PutRecord, but
// an existing record at the given rkey is an error rather than replaced.
func (p *PearServer) CreateRecord(w http.ResponseWriter, r *http.Request) {
	p.writeRecord(w, r, true /* create */)
}

// writeRecord writes the record in the request body, refusing to replace an
// existing one when create is set. createRecord's input is putRecord's
// without swapRecord, so one decoder serves both.
func (p *PearServer) writeRecord(w http.ResponseWriter, r *http.Request, create bool) {
	ctx := r.Context()
	var input recordwire.SpacePutRecordInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	if opt.Val(input.Validate) {
		httpx.WriteNotSupported(ctx, w, "validate is not yet supported")
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(r.Context(), w, input.Space, "space uri")
	if !ok {
		return
	}
	hosted, ok := p.hostedHere(w, r, spaceURI)
	if !ok {
		return
	}
	opts := []utils.Opt[authn.EndpointOptions]{authn.WithMethods(authn.ValidatorMethodOAuth)}
	if hosted {
		opts = append(opts, authn.WithSpace(spaceURI, spacepolicy.ActionWrite))
	}
	credInfo, ok := p.validator.Request(opts...).Validate(w, r)
	if !ok {
		return
	}
	repo, ok := httpx.ParseDIDInput(ctx, w, input.Repo, "repo")
	if !ok {
		return
	}
	if credInfo.Subject != repo {
		httpx.WriteInvalidRequest(ctx, w, "can't write to other repo", fmt.Errorf("wrong repo"))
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
	results, ok := p.writeRecords(w, r, credInfo, spaceURI, repo, []spaces.Write{{
		Action: action, Collection: collection, Rkey: rkey, Value: recordBytes,
	}})
	if !ok {
		return
	}
	httpx.WriteJSON(ctx, w, comatproto.SpacePutRecord_Output{
		Uri: results[0].URI.AtSpace().String(),
		Cid: results[0].Cid.String(),
	})
}
