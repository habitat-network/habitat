package space

import (
	"encoding/json"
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

// ListWriters implements com.atproto.space.listWriters: the space's writer set
// with each repo's latest state, either a repoWrite or, for a repo the
// authority removed, a repoRemoved. The cursor is a space revision and only
// repos updated after it are listed, in ascending space revision, at most
// limit of them. The returned cursor is the last listed repo's spaceRev, and
// it is left out when nothing is listed: a client that pages until the cursor
// is absent stops there, and asking from the last cursor never repeats it.
func ListWriters(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoSpaceListWritersParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodSpaceCredential)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if err := caller.ReadSpace(ctx, spaceURI); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	var since syntax.TID
	if params.Cursor != "" {
		since, err = syntax.ParseTID(params.Cursor)
		if err != nil {
			httpx.WriteInvalidRequest(ctx, w, "invalid cursor", err)
			return
		}
	}
	limit := int(params.Limit)
	if limit <= 0 {
		limit = 100
	} else if limit > 1000 {
		limit = 1000
	}
	_, repos, err := s.SpacesStore.ListWritersSince(ctx, spaceURI, since)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list writers: %w", err))
		return
	}
	if len(repos) > limit {
		repos = repos[:limit]
	}
	views := make([]any, len(repos))
	for i, repo := range repos {
		if repo.Removed {
			views[i] = comatproto.ComAtprotoSpaceDefsRepoRemoved{
				Repo:     repo.DID.String(),
				SpaceRev: repo.SpaceRev.String(),
			}
			continue
		}
		views[i] = comatproto.ComAtprotoSpaceDefsRepoWrite{
			Repo:     repo.DID.String(),
			RepoRev:  repo.Rev,
			Data:     repo.Hash,
			SpaceRev: repo.SpaceRev.String(),
		}
	}
	var cursor string
	if len(repos) > 0 {
		cursor = repos[len(repos)-1].SpaceRev.String()
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpaceListWritersOutput{
		Repos:  views,
		Cursor: cursor,
	})

}

// RemoveWriter implements com.atproto.space.removeWriter: the space authority
// takes a repo out of the writer set. It is a no-op for a repo that is not a
// writer, and the repo returns on its next authorized write.
func RemoveWriter(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpaceRemoveWriterInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	repo, ok := httpx.ParseDIDInput(ctx, w, input.Repo, "repo")
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if err := caller.ManageSpace(ctx, spaceURI, authn.ManageRemoveWriter); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	err = s.SpacesStore.RemoveWriter(ctx, spaceURI, repo)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("remove writer: %w", err))
		return
	}
}
