package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	comatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/syntax"
	lexutil "github.com/bluesky-social/indigo/lex/util"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
)

// ListWriters implements com.atproto.space.listWriters: the space's writer set
// with each repo's latest state, either a repoWrite or, for a repo the
// authority removed, a repoRemoved. The cursor is a space revision and only
// repos updated after it are listed, in ascending space revision, at most
// limit of them. The returned cursor is the last listed repo's spaceRev, and
// it is left out when nothing is listed: a client that pages until the cursor
// is absent stops there, and asking from the last cursor never repeats it.
func (p *PearServer) ListWriters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params spaceListWritersParams
	if err := p.decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	caller, err := p.authn.Authenticate(r, authn.ValidatorMethodSpaceCredential)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	if err := caller.ReadSpace(ctx, spaceURI); err != nil {
		p.fail(w, r, err)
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
	_, repos, err := p.spacesStore.ListWritersSince(ctx, spaceURI, since)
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
	views := make([]*comatproto.SpaceListWriters_Output_Repos_Elem, len(repos))
	for i, repo := range repos {
		if repo.Removed {
			views[i] = &comatproto.SpaceListWriters_Output_Repos_Elem{
				SpaceDefs_RepoRemoved: &comatproto.SpaceDefs_RepoRemoved{
					Repo:     repo.DID.String(),
					SpaceRev: repo.SpaceRev.String(),
				},
			}
			continue
		}
		views[i] = &comatproto.SpaceListWriters_Output_Repos_Elem{
			SpaceDefs_RepoWrite: &comatproto.SpaceDefs_RepoWrite{
				Repo:     repo.DID.String(),
				RepoRev:  repo.Rev,
				Data:     lexutil.LexBytes(repo.Hash),
				SpaceRev: repo.SpaceRev.String(),
			},
		}
	}
	var cursor string
	if len(repos) > 0 {
		cursor = repos[len(repos)-1].SpaceRev.String()
	}
	httpx.WriteJSON(ctx, w, comatproto.SpaceListWriters_Output{
		Repos:  views,
		Cursor: opt.String(cursor),
	})
}

// RemoveWriter implements com.atproto.space.removeWriter: the space authority
// takes a repo out of the writer set. It is a no-op for a repo that is not a
// writer, and the repo returns on its next authorized write.
func (p *PearServer) RemoveWriter(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.SpaceRemoveWriter_Input
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	if _, ok = p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth),
		authn.WithSpace(spaceURI, spacepolicy.ActionManage),
	).Validate(w, r); !ok {
		return
	}
	repo, ok := httpx.ParseDIDInput(ctx, w, input.Repo, "repo")
	if !ok {
		return
	}
	err := p.spacesStore.RemoveWriter(ctx, spaceURI, repo)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("remove writer: %w", err))
		return
	}
}
