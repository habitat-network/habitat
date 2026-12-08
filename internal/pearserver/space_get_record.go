package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/api/comatproto"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func (p *PearServer) GetRecord(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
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
	collection, ok := httpx.ParseNSIDInput(ctx, w, q.Get("collection"), "collection")
	if !ok {
		return
	}
	rkey, err := syntax.ParseRecordKey(q.Get("rkey"))
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid rkey", err)
		return
	}
	repo, ok := httpx.ParseDIDInput(ctx, w, q.Get("repo"), "repo")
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
	value, err := json.Marshal(rec.Value)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("marshal record value: %w", err))
		return
	}
	httpx.WriteJSON(r.Context(), w, comatproto.SpaceGetRecord_Output{
		Uri:   uri,
		Cid:   rec.Cid.String(),
		Value: value,
	})
}
