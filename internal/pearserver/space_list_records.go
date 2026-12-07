package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	comatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/recordwire"
	"github.com/habitat-network/habitat/internal/spaces"
)

func (p *PearServer) ListRecords(w http.ResponseWriter, r *http.Request) {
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
	var filterCollection *syntax.NSID
	if q.Get("collection") != "" {
		c, ok := httpx.ParseNSIDInput(ctx, w, q.Get("collection"), "collection filter")
		if !ok {
			return
		}
		filterCollection = &c
	}
	repo, ok := httpx.ParseDIDInput(ctx, w, q.Get("repo"), "repo")
	if !ok {
		return
	}
	records, next, err := p.spacesStore.ListRecordsPage(
		ctx,
		spaceURI,
		repo,
		filterCollection,
		int(limitParam),
		q.Get("cursor"),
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
	views := make([]recordwire.SpaceListRecordsRecord, len(records))
	for i, rec := range records {
		views[i] = recordwire.SpaceListRecordsRecord{
			SpaceListRecords_Record: comatproto.SpaceListRecords_Record{
				Collection: rec.Collection.String(),
				Rkey:       rec.Rkey.String(),
				Cid:        rec.Cid.String(),
			},
		}
		if !excludeValuesParam {
			views[i].Value = rec.Value
		}
	}
	httpx.WriteJSON(
		ctx,
		w,
		recordwire.SpaceListRecordsOutput{
			SpaceListRecords_Output: comatproto.SpaceListRecords_Output{Cursor: opt.String(next)},
			Records:                 views,
		},
	)
}
