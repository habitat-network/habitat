package pearserver

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/recordwire"
	"github.com/habitat-network/habitat/internal/search"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

// maxSearchLimit is the largest page searchRecords returns.
const maxSearchLimit = 100

func (p *PearServer) SearchRecords(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if p.searcher == nil {
		httpx.WriteNotSupported(ctx, w, "search is not configured on this server")
		return
	}
	query := r.URL.Query()
	limitParam, ok := httpx.QueryInt(ctx, w, query, "limit")
	if !ok {
		return
	}
	snippetLengthParam, ok := httpx.QueryInt(ctx, w, query, "snippetLength")
	if !ok {
		return
	}
	if query.Get("q") == "" {
		httpx.WriteInvalidRequest(ctx, w, "q is required", nil)
		return
	}
	if limitParam < 0 || limitParam > maxSearchLimit {
		httpx.WriteInvalidRequest(
			ctx,
			w,
			fmt.Sprintf("limit must be between 1 and %d", maxSearchLimit),
			nil,
		)
		return
	}
	if snippetLengthParam < 0 || snippetLengthParam > search.MaxSnippetLength {
		httpx.WriteInvalidRequest(
			ctx,
			w,
			fmt.Sprintf("snippetLength must be between 1 and %d", search.MaxSnippetLength),
			nil,
		)
		return
	}
	q := search.Query{
		Text:          query.Get("q"),
		Limit:         int(limitParam),
		SnippetLength: int(snippetLengthParam),
		Cursor:        query.Get("cursor"),
	}
	for _, c := range query["collection"] {
		collection, ok := httpx.ParseNSIDInput(ctx, w, c, "collection filter")
		if !ok {
			return
		}
		q.Collections = append(q.Collections, collection)
	}
	if query.Get("org") != "" {
		org, ok := httpx.ParseDIDInput(ctx, w, query.Get("org"), "org")
		if !ok {
			return
		}
		q.Org = org
	}
	if query.Get("repo") != "" {
		repo, ok := httpx.ParseDIDInput(ctx, w, query.Get("repo"), "repo")
		if !ok {
			return
		}
		q.Repos = []syntax.DID{repo}
	}

	validateOpts := []utils.Opt[authn.EndpointOptions]{
		authn.WithMethods(
			authn.ValidatorMethodOAuth,
			authn.ValidatorMethodServiceAuth,
			authn.ValidatorMethodSpaceCredential,
		),
	}
	if query.Get("space") != "" {
		space, ok := httpx.ParseSpaceURIInput(ctx, w, query.Get("space"), "space uri")
		if !ok {
			return
		}
		// Checks the caller can read the space, as listRecords does.
		validateOpts = append(validateOpts, authn.WithSpace(space, spacepolicy.ActionRead))
		q.Spaces = []habitat_syntax.SpaceURI{space}
		if q.Org != "" && q.Org != space.SpaceAuthority() {
			httpx.WriteInvalidRequest(ctx, w, "space is not owned by org", nil)
			return
		}
		q.Org = space.SpaceAuthority()
	}
	credInfo, ok := p.validator.Request(validateOpts...).Validate(w, r)
	if !ok {
		return
	}
	// A space credential's space implies the org. Anything else searches one
	// org at a time.
	if q.Org == "" && credInfo.Space == "" {
		httpx.WriteInvalidRequest(ctx, w, "org or space is required", nil)
		return
	}

	var page search.Page
	var err error
	if credInfo.Space != "" {
		// A space credential reads only its own space, all of it.
		q.Spaces = []habitat_syntax.SpaceURI{credInfo.Space}
		q.Org = credInfo.Space.SpaceAuthority()
		page, err = p.searcher.SearchSpaces(ctx, q)
	} else {
		// The index only matches what the caller may read.
		page, err = p.searcher.Search(ctx, credInfo.Subject, q)
	}
	if errors.Is(err, search.ErrInvalidCursor) {
		httpx.WriteInvalidRequest(ctx, w, "invalid cursor", err)
		return
	}
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("search records: %w", err))
		return
	}

	out := recordwire.SpaceSearchRecordsOutput{
		SpaceSearchRecords_Output: habitat.SpaceSearchRecords_Output{
			Cursor: opt.String(page.Cursor),
		},
		Records: make([]recordwire.SpaceSearchRecordsRecord, len(page.Matches)),
	}
	for i, m := range page.Matches {
		out.Records[i] = recordwire.SpaceSearchRecordsRecord{
			SpaceSearchRecords_Record: habitat.SpaceSearchRecords_Record{
				Uri:     m.URI.AtSpace().String(),
				Space:   m.Record.Space.AtSpace().String(),
				Cid:     m.Record.Cid.String(),
				Snippet: opt.String(m.Snippet),
			},
			Value: m.Record.Value,
		}
	}
	httpx.WriteJSON(ctx, w, out)
}
