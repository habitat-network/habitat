package space

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/search"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// maxSearchLimit is the largest page searchRecords returns.
const maxSearchLimit = 100

func SearchRecords(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.Searcher == nil {
		httpx.WriteNotSupported(ctx, w, "search is not configured on this server")
		return
	}
	var params habitat.NetworkHabitatSpaceSearchRecordsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	if params.Q == "" {
		httpx.WriteInvalidRequest(ctx, w, "q is required", nil)
		return
	}
	if params.Limit < 0 || params.Limit > maxSearchLimit {
		httpx.WriteInvalidRequest(
			ctx,
			w,
			fmt.Sprintf("limit must be between 1 and %d", maxSearchLimit),
			nil,
		)
		return
	}
	if params.SnippetLength < 0 || params.SnippetLength > search.MaxSnippetLength {
		httpx.WriteInvalidRequest(
			ctx,
			w,
			fmt.Sprintf("snippetLength must be between 1 and %d", search.MaxSnippetLength),
			nil,
		)
		return
	}
	q := search.Query{
		Text:          params.Q,
		Limit:         int(params.Limit),
		SnippetLength: int(params.SnippetLength),
		Cursor:        params.Cursor,
	}
	for _, c := range params.Collection {
		collection, ok := httpx.ParseNSIDInput(ctx, w, c, "collection filter")
		if !ok {
			return
		}
		q.Collections = append(q.Collections, collection)
	}
	if params.Org != "" {
		org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
		if !ok {
			return
		}
		q.Org = org
	}
	if params.Repo != "" {
		repo, ok := httpx.ParseDIDInput(ctx, w, params.Repo, "repo")
		if !ok {
			return
		}
		q.Repos = []syntax.DID{repo}
	}

	var space habitat_syntax.SpaceURI
	if params.Space != "" {
		var ok bool
		space, ok = httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
		if !ok {
			return
		}
		if q.Org != "" && q.Org != space.SpaceAuthority() {
			httpx.WriteInvalidRequest(ctx, w, "space is not owned by org", nil)
			return
		}
		q.Spaces = []habitat_syntax.SpaceURI{space}
		q.Org = space.SpaceAuthority()
	}
	caller, err := s.Authenticator.Authenticate(
		r,
		authn.ValidatorMethodOAuth,
		authn.ValidatorMethodServiceAuth,
		authn.ValidatorMethodSpaceCredential,
	)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if space != "" {
		// The caller must read the space, as for listRecords.
		if err := caller.ReadSpace(ctx, space); err != nil {
			handlers.Fail(w, r, err)
			return
		}
	}
	grant, err := caller.Reads(ctx)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}

	if _, ok := caller.Subject(); !ok && grant.Space == "" {
		// An installed app names no account, and is not served search yet.
		handlers.Fail(w, r, authn.ErrNoCredential)
		return
	}

	var page search.Page
	switch {
	case grant.Space != "":
		// A space credential reads only its own space, all of it.
		q.Spaces = []habitat_syntax.SpaceURI{grant.Space}
		q.Org = grant.Space.SpaceAuthority()
		page, err = s.Searcher.SearchSpaces(ctx, q)
	case q.Org == "":
		httpx.WriteInvalidRequest(ctx, w, "org or space is required", nil)
		return
	default:
		if grant.OneSpace && space == "" {
			// The index matches what the group may read, which is more than
			// the caller may. Only a space the caller was just checked to read
			// is searched.
			httpx.WriteInvalidRequest(ctx, w, "a group session searches one space: pass space", nil)
			return
		}
		// The index only matches what the reader may read.
		page, err = s.Searcher.Search(ctx, grant.Reader, q)
	}
	if errors.Is(err, search.ErrInvalidCursor) {
		httpx.WriteInvalidRequest(ctx, w, "invalid cursor", err)
		return
	}
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("search records: %w", err))
		return
	}

	out := habitat.NetworkHabitatSpaceSearchRecordsOutput{
		Cursor:  page.Cursor,
		Records: make([]habitat.NetworkHabitatSpaceSearchRecordsRecord, len(page.Matches)),
	}
	for i, m := range page.Matches {
		out.Records[i] = habitat.NetworkHabitatSpaceSearchRecordsRecord{
			Uri:     m.URI.AtSpace().String(),
			Space:   m.Record.Space.AtSpace().String(),
			Cid:     m.Record.Cid.String(),
			Value:   m.Record.Value,
			Snippet: m.Snippet,
		}
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, out)
}
