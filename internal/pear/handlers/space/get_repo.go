package space

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	"github.com/habitat-network/habitat/internal/utils"
)

func GetRepo(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoSpaceGetRepoParams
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
	repoDID, ok := httpx.ParseDIDInput(ctx, w, params.Repo, "repo")
	if !ok {
		return
	}
	mac, ok := requestMAC(s, w, r, caller, repoDID, spacecommit.CommitMACType)
	if !ok {
		return
	}
	commit, blocks, err := s.SpacesStore.RepoSnapshot(ctx, spaceURI, repoDID)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("repo snapshot: %w", err))
		return
	}
	if commit == nil {
		httpx.WriteRepoNotFound(ctx, w, spaces.ErrRepoNotFound)
		return
	}

	starBytes, err := spaces.SerializeRepoStar(spaceURI, repoDID, *commit, blocks)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("serialize star: %w", err))
		return
	}

	if err := mac.setCommit(w, *commit); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.dasl.star")
	if _, err := w.Write(starBytes); err != nil {
		utils.LogAndHTTPError(ctx, w, err, "write star", http.StatusInternalServerError)
	}
}
