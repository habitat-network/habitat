package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
)

func (p *PearServer) ListRepoOps(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params habitat.NetworkHabitatSpaceListRepoOpsParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid query params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	cred, ok := p.validator.Request(
		specAuth(r, authn.ValidatorMethodOAuth, authn.ValidatorMethodSpaceCredential),
		authn.WithSpace(spaceURI, spacepolicy.ActionRead),
	).Validate(w, r)
	if !ok {
		return
	}
	repoDID, ok := httpx.ParseDIDInput(ctx, w, params.Repo, "repo")
	if !ok {
		return
	}
	// Required on every page with a space credential, including for a repo
	// that turns out to have no commit (whose pages carry no MAC).
	mac, ok := p.requestMAC(w, r, cred, repoDID, spacecommit.CommitMACType)
	if !ok {
		return
	}

	limit := int(params.Limit)
	if limit <= 0 {
		limit = 100
	}

	// The cursor is the rev of the last op on the previous page, and takes
	// precedence over since (the caller's sync position) as the lexicon says.
	since := params.Since
	if params.Cursor != "" {
		since = params.Cursor
	}
	records, commit, err := p.spacesStore.ListRepoOps(ctx, spaceURI, repoDID, since, limit)
	if errors.Is(err, spaces.ErrRevTooFar) {
		httpx.WriteError(ctx, w, "RevNotFound",
			"since revision is ahead of the repo head", http.StatusBadRequest)
		return
	}
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list repo ops: %w", err))
		return
	}
	// Every page carries the current commit, so every page carries its MAC.
	if commit != nil {
		if err := mac.setCommit(w, *commit); err != nil {
			httpx.WriteServerError(ctx, w, err)
			return
		}
	}
	// The last page is the one without a cursor. A short page is the last; a
	// full one may not be, and if it happens to end on the head the next,
	// empty page ends the listing.
	var cursor string
	if len(records) == limit {
		cursor = records[len(records)-1].Rev
	}

	if httpx.IsComAtprotoRequest(r) {
		ops := make([]comatproto.ComAtprotoSpaceListRepoOpsOpEntry, len(records))
		for i, rec := range records {
			ops[i] = comatproto.ComAtprotoSpaceListRepoOpsOpEntry{
				Rev:        rec.Rev,
				Collection: rec.Collection.String(),
				Rkey:       rec.Rkey.String(),
				Prev:       opPrev(rec),
				Cid:        opCid(rec),
			}
			// A delete has no value, which is left out rather than null.
			if !params.ExcludeValues && rec.Value != nil {
				ops[i].Value = rec.Value
			}
		}
		output := comatproto.ComAtprotoSpaceListRepoOpsOutput{Ops: ops, Cursor: cursor}
		if commit != nil {
			output.Commit = new(commit.ToComAtprotoXRPC())
		}
		httpx.WriteJSON(r.Context(), w, output)
		return
	}
	ops := make([]habitat.NetworkHabitatSpaceListRepoOpsOpEntry, len(records))
	for i, rec := range records {
		ops[i] = habitat.NetworkHabitatSpaceListRepoOpsOpEntry{
			Rev:        rec.Rev,
			Collection: rec.Collection.String(),
			Rkey:       rec.Rkey.String(),
			Prev:       opPrev(rec),
			Cid:        opCid(rec),
		}
		if !params.ExcludeValues && rec.Value != nil {
			ops[i].Value = rec.Value
		}
	}

	output := habitat.NetworkHabitatSpaceListRepoOpsOutput{Ops: ops, Cursor: cursor}
	if commit != nil {
		output.Commit = new(commit.ToXRPC())
	}
	httpx.WriteJSON(r.Context(), w, output)
}

// opPrev is an op's previous cid, or nil (encoded as null, as the lexicon
// requires) for a create, which has none.
func opPrev(rec spaces.Record) *string {
	if rec.Prev == "" {
		return nil
	}
	return &rec.Prev
}

// opCid is an op's cid, or nil (encoded as null) for a delete.
func opCid(rec spaces.Record) *string {
	if !rec.Cid.Defined() {
		return nil
	}
	return new(rec.Cid.String())
}
