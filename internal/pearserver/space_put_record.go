package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

// PutRecord implements com.atproto.space.putRecord (and
// network.habitat.space.putRecord): it creates or replaces a record. An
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
	var input habitat.NetworkHabitatSpacePutRecordInput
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
	remote, ok := p.hostedElsewhere(w, r, spaceURI)
	if !ok {
		return
	}
	opts := []utils.Opt[authn.EndpointOptions]{specAuth(r, authn.ValidatorMethodOAuth)}
	if !remote {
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
	if remote {
		p.putRemoteRecord(w, r, spaceURI, repo, collection, rkey, create, recordBytes)
		return
	}
	if p.putGuardedRecord(w, r, credInfo, spaceURI, repo, collection, rkey, create, recordBytes) {
		return
	}
	if create {
		p.createLocalRecord(w, r, spaceURI, repo, collection, rkey, recordBytes)
		return
	}
	recordURI, cid, err := p.spacesStore.PutRecord(
		ctx,
		spaceURI,
		repo,
		collection,
		rkey,
		recordBytes,
	)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("put record: %w", err))
		return
	}
	httpx.WriteJSON(r.Context(), w, habitat.NetworkHabitatSpacePutRecordOutput{
		Uri: recordURI.AtSpace().String(),
		Cid: cid.String(),
	})
}

// createLocalRecord is createRecord for a space hosted here. The record is
// written as a create, so the store refuses it inside the write's transaction
// when the rkey is taken, and a concurrent create of the same rkey can't also
// succeed.
func (p *PearServer) createLocalRecord(
	w http.ResponseWriter,
	r *http.Request,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	value spaces.MarshaledRecord,
) {
	ctx := r.Context()
	results, err := p.spacesStore.ApplyWrites(ctx, space, repo, []spaces.Write{{
		Action: spaces.WriteCreate, Collection: collection, Rkey: rkey, Value: value,
	}})
	switch {
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteSpaceNotFound(ctx, w, err)
	case errors.Is(err, spaces.ErrRecordAlreadyExists):
		httpx.WriteRecordAlreadyExists(ctx, w, err)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("create record: %w", err))
	default:
		httpx.WriteJSON(ctx, w, habitat.NetworkHabitatSpacePutRecordOutput{
			Uri: results[0].URI.AtSpace().String(),
			Cid: results[0].Cid.String(),
		})
	}
}

// putGuardedRecord writes the record through the Atmosphere Groups write
// rules when the space is under a group policy and the writer is the group
// itself, and reports whether it did, answering on w. A record in a group
// space is created at its rkey, or updated when one exists.
func (p *PearServer) putGuardedRecord(
	w http.ResponseWriter,
	r *http.Request,
	cred *authn.CredentialInfo,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	create bool,
	value spaces.MarshaledRecord,
) bool {
	ctx := r.Context()
	write := spaces.Write{
		Action: spaces.WriteCreate, Collection: collection, Rkey: rkey, Value: value,
	}
	if rkey == "" {
		write.Rkey = syntax.RecordKey(syntax.NewTIDNow(0).String())
	} else if !create {
		_, err := p.spacesStore.GetRecord(ctx, space, repo, collection, rkey)
		if err == nil {
			write.Action = spaces.WriteUpdate
		} else if !errors.Is(err, spaces.ErrRecordNotFound) &&
			!errors.Is(err, spaces.ErrSpaceNotFound) {
			httpx.WriteServerError(ctx, w, fmt.Errorf("get record: %w", err))
			return true
		}
	}
	results, handled, ok := p.guardAtgrpWrites(w, r, cred, space, repo, []spaces.Write{write})
	if !ok {
		return true
	}
	if !handled {
		return false
	}
	httpx.WriteJSON(ctx, w, habitat.NetworkHabitatSpacePutRecordOutput{
		Uri: results[0].URI.AtSpace().String(),
		Cid: results[0].Cid.String(),
	})
	return true
}
