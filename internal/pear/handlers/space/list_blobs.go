package space

import (
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

const (
	defaultListBlobsLimit = 500
	maxListBlobsLimit     = 1000
)

// ListBlobs serves com.atproto.space.listBlobs: the blob CIDs referenced by
// records in one repo of a space, paged by cid.
func ListBlobs(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoSpaceListBlobsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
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
	repo, ok := httpx.ParseDIDInput(ctx, w, params.Repo, "repo")
	if !ok {
		return
	}
	limit := int(params.Limit)
	if limit == 0 {
		limit = defaultListBlobsLimit
	}
	if limit < 1 || limit > maxListBlobsLimit {
		httpx.WriteInvalidRequest(ctx, w, "limit out of range", nil)
		return
	}
	// Fetch one extra row to know whether another page exists.
	cids, err := s.SpacesStore.ListBlobCIDs(ctx, spaceURI, repo, params.Cursor, limit+1)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list blobs: %w", err))
		return
	}
	out := comatproto.ComAtprotoSpaceListBlobsOutput{Cids: cids}
	if len(cids) > limit {
		out.Cids = cids[:limit]
		out.Cursor = out.Cids[limit-1]
	}
	if out.Cids == nil {
		out.Cids = []string{}
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, out)
}
