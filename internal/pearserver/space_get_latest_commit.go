package pearserver

import (
	"fmt"
	"net/http"

	comatproto "github.com/bluesky-social/indigo/api/atproto"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
)

func (p *PearServer) GetLatestCommit(w http.ResponseWriter, r *http.Request) {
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
	repoDID, ok := httpx.ParseDIDInput(ctx, w, q.Get("repo"), "repo")
	if !ok {
		return
	}
	mac, ok := p.requestMAC(w, r, caller, repoDID, spacecommit.CommitMACType)
	if !ok {
		return
	}

	commit, err := p.spacesStore.RepoHeadCommit(ctx, spaceURI, repoDID)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("repo head commit: %w", err))
		return
	}
	if commit == nil {
		httpx.WriteRepoNotFound(ctx, w, spaces.ErrRepoNotFound)
		return
	}

	if err := mac.setCommit(w, *commit); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	httpx.WriteJSON(ctx, w, comatproto.SpaceGetLatestCommit_Output{
		Commit: new(commit.ToXRPC()),
	})
}
