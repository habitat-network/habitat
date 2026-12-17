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
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func GetRecord(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoSpaceGetRecordParams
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
	mac, ok := requestMAC(s, w, r, caller, repo, spacecommit.RecordMACType)
	if !ok {
		return
	}
	rec, err := s.SpacesStore.GetRecord(ctx, spaceURI, repo, collection, rkey)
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
	httpx.WriteJSON(r.Context(), w, http.StatusOK, comatproto.ComAtprotoSpaceGetRecordOutput{
		Uri:   uri,
		Cid:   rec.Cid.String(),
		Value: rec.Value,
	})

}
