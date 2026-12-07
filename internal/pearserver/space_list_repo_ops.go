package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	comatproto "github.com/bluesky-social/indigo/api/atproto"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/recordwire"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
)

func (p *PearServer) ListRepoOps(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	excludeValuesParam, ok := httpx.QueryBool(ctx, w, q, "excludeValues")
	if !ok {
		return
	}
	limitParam, ok := httpx.QueryInt(ctx, w, q, "limit")
	if !ok {
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, q.Get("space"), "space uri")
	if !ok {
		return
	}
	caller, err := p.authn.Authenticate(
		r, authn.ValidatorMethodOAuth, authn.ValidatorMethodSpaceCredential,
	)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	if err := caller.ReadSpace(ctx, spaceURI); err != nil {
		p.fail(w, r, err)
		return
	}
	repoDID, ok := httpx.ParseDIDInput(ctx, w, q.Get("repo"), "repo")
	if !ok {
		return
	}
	// Required on every page with a space credential, including for a repo
	// that turns out to have no commit (whose pages carry no MAC).
	mac, ok := p.requestMAC(w, r, caller, repoDID, spacecommit.CommitMACType)
	if !ok {
		return
	}

	limit := int(limitParam)
	if limit <= 0 {
		limit = 100
	}

	// The cursor is the rev of the last op on the previous page, and takes
	// precedence over since (the caller's sync position) as the lexicon says.
	since := q.Get("since")
	if q.Get("cursor") != "" {
		since = q.Get("cursor")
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
	// The lexicon requires the commit on every page, so a repo with none
	// does not exist as far as sync is concerned.
	if commit == nil {
		httpx.WriteRepoNotFound(ctx, w, spaces.ErrRepoNotFound)
		return
	}
	// Every page carries the current commit, so every page carries its MAC.
	if err := mac.setCommit(w, *commit); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	// The last page is the one without a cursor. A short page is the last; a
	// full one may not be, and if it happens to end on the head the next,
	// empty page ends the listing.
	var cursor string
	if len(records) == limit {
		cursor = records[len(records)-1].Rev
	}

	ops := make([]recordwire.SpaceListRepoOpsOpEntry, len(records))
	for i, rec := range records {
		ops[i] = recordwire.SpaceListRepoOpsOpEntry{
			SpaceListRepoOps_OpEntry: comatproto.SpaceListRepoOps_OpEntry{
				Rev:        rec.Rev,
				Collection: rec.Collection.String(),
				Rkey:       rec.Rkey.String(),
				Prev:       opPrev(rec),
				Cid:        opCid(rec),
			},
		}
		// A delete has no value, which is left out rather than null.
		if !excludeValuesParam && rec.Value != nil {
			ops[i].Value = rec.Value
		}
	}
	output := recordwire.SpaceListRepoOpsOutput{
		SpaceListRepoOps_Output: comatproto.SpaceListRepoOps_Output{
			Cursor: opt.String(cursor),
			Commit: new(commit.ToXRPC()),
		},
		Ops: ops,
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
