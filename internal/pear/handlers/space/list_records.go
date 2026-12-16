package space

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spaces"
)

func ListRecords(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoSpaceListRecordsParams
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
	records, next, err := s.SpacesStore.ListRecordsPage(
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
		w, http.StatusOK,

		comatproto.ComAtprotoSpaceListRecordsOutput{Records: views, Cursor: next})

}
