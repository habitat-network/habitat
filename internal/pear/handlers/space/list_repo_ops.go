package space

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
)

func ListRepoOps(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoSpaceListRepoOpsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid query params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(
		r, authn.ValidatorMethodOAuth, authn.ValidatorMethodSpaceCredential,
	)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if err := caller.ReadSpace(ctx, spaceURI); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	repoDID, ok := httpx.ParseDIDInput(ctx, w, params.Repo, "repo")
	if !ok {
		return
	}
	// Required on every page with a space credential, including for a repo
	// that turns out to have no commit (whose pages carry no MAC).
	mac, ok := requestMAC(s, w, r, caller, repoDID, spacecommit.CommitMACType)
	if !ok {
		return
	}

	limit := int(params.Limit)
	if limit <= 0 {
		limit = 100
	}

	// The cursor is the position after the last op of the previous page, and
	// takes precedence over since (the caller's sync position) as the
	// lexicon says.
	var after spaces.OpCursor
	if params.Cursor != "" {
		after, err = spaces.ParseOpCursor(params.Cursor)
		if err != nil {
			httpx.WriteError(ctx, w, "InvalidCursor", "invalid cursor", http.StatusBadRequest)
			return
		}
	} else if params.Since != "" {
		since, err := syntax.ParseTID(params.Since)
		if err != nil {
			httpx.WriteInvalidRequest(ctx, w, "since is not a revision", err)
			return
		}
		after = spaces.OpsAfter(since)
	}
	page, err := s.SpacesStore.ListRepoOps(ctx, spaceURI, repoDID, after, limit)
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
	if page.Commit == nil {
		httpx.WriteRepoNotFound(ctx, w, spaces.ErrRepoNotFound)
		return
	}
	// Every page carries the current commit, so every page carries its MAC.
	if err := mac.setCommit(w, *page.Commit); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	// The last page is the one without a cursor. A short page is the last; a
	// full one may not be, and if it happens to end on the head the next,
	// empty page ends the listing.
	var cursor string
	if len(page.Ops) == limit {
		cursor = string(page.Next)
	}

	ops := make([]comatproto.ComAtprotoSpaceListRepoOpsOpEntry, len(page.Ops))
	for i, op := range page.Ops {
		ops[i] = comatproto.ComAtprotoSpaceListRepoOpsOpEntry{
			Rev:        op.Rev.String(),
			Collection: op.Collection.String(),
			Rkey:       op.Rkey.String(),
			Prev:       cidOrNull(op.Prev),
			Cid:        cidOrNull(op.Cid),
		}
		// Left out, rather than null, for a delete and for a write whose
		// record has changed since.
		if !params.ExcludeValues && op.Value != nil {
			ops[i].Value = op.Value
		}
	}
	output := comatproto.ComAtprotoSpaceListRepoOpsOutput{
		Ops:    ops,
		Cursor: cursor,
		Commit: page.Commit.ToXRPC(),
	}
	httpx.WriteJSON(r.Context(), w, http.StatusOK, output)
}

// cidOrNull is c, or nil (encoded as null, as the lexicon requires) when it
// is undefined: an op's cid for a delete, and its prev for a create.
func cidOrNull(c cid.Cid) *string {
	if !c.Defined() {
		return nil
	}
	return new(c.String())
}
