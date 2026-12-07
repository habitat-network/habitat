package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	comatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/recordwire"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func (p *PearServer) GetRecord(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params spaceGetRecordParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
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
	collection, ok := httpx.ParseNSIDInput(ctx, w, params.Collection, "collection")
	if !ok {
		return
	}
	rkey, err := syntax.ParseRecordKey(params.Rkey)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid rkey", err)
		return
	}
	repo, ok := httpx.ParseDIDInput(ctx, w, params.Repo, "repo")
	if !ok {
		return
	}
	mac, ok := p.requestMAC(w, r, caller, repo, spacecommit.RecordMACType)
	if !ok {
		return
	}
	rec, err := p.spacesStore.GetRecord(ctx, spaceURI, repo, collection, rkey)
	if errors.Is(err, spaces.ErrRecordNotFound) {
		httpx.WriteRecordNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get record: %w", err))
		return
	}
	uri := habitat_syntax.ConstructSpaceRecordURI(spaceURI, repo, collection, rec.Rkey).
		AtSpace().
		String()
	if err := mac.setRecord(w, uri, rec.Cid); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	httpx.WriteJSON(r.Context(), w, recordwire.SpaceGetRecordOutput{
		SpaceGetRecord_Output: comatproto.SpaceGetRecord_Output{
			Uri: uri,
			Cid: rec.Cid.String(),
		},
		Value: rec.Value,
	})
}
