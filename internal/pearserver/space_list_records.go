package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
)

func (p *PearServer) ListRecords(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoSpaceListRecordsParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	_, ok = p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth, authn.ValidatorMethodSpaceCredential),
		authn.WithSpace(spaceURI, spacepolicy.ActionRead),
	).Validate(w, r)
	if !ok {
		return
	}
	var filterCollection *syntax.NSID
	if params.Collection != "" {
		c, ok := httpx.ParseNSIDInput(ctx, w, params.Collection, "collection filter")
		if !ok {
			return
		}
		filterCollection = &c
	}
	repo, ok := httpx.ParseDIDInput(ctx, w, params.Repo, "repo")
	if !ok {
		return
	}
	records, next, err := p.spacesStore.ListRecordsPage(
		ctx,
		spaceURI,
		repo,
		filterCollection,
		int(params.Limit),
		params.Cursor,
		false, /* reverse */
	)
	if errors.Is(err, spaces.ErrInvalidCursor) {
		httpx.WriteError(ctx, w, "InvalidCursor", "invalid cursor", http.StatusBadRequest)
		return
	}
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list records: %w", err))
		return
	}
	views := make([]comatproto.ComAtprotoSpaceListRecordsRecord, len(records))
	for i, rec := range records {
		views[i] = comatproto.ComAtprotoSpaceListRecordsRecord{
			Collection: rec.Collection.String(),
			Rkey:       rec.Rkey.String(),
			Cid:        rec.Cid.String(),
		}
		if !params.ExcludeValues {
			views[i].Value = rec.Value
		}
	}
	httpx.WriteJSON(
		ctx,
		w,
		comatproto.ComAtprotoSpaceListRecordsOutput{Records: views, Cursor: next},
	)
}
