package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	atgrp_policy "github.com/habitat-network/habitat/internal/spacepolicy/atgrp"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// CommunitySource lists the org.atgrp groups a user belongs to and their
// roles in each. [atgrp.Store] implements it.
type CommunitySource interface {
	// MemberSpaces returns the members space of every org.atgrp group user
	// belongs to.
	MemberSpaces(ctx context.Context, user syntax.DID) ([]habitat_syntax.SpaceURI, error)
	// MemberRoles returns the roles user holds in group.
	MemberRoles(ctx context.Context, group, user syntax.DID) ([]atgrp_policy.RoleID, error)
}

// RecordGetter batch-fetches records. [spaces.Store] implements it.
type RecordGetter interface {
	GetRecords(
		ctx context.Context,
		uris []habitat_syntax.SpaceRecordURI,
	) ([]spaces.Record, error)
}

// CollectionSource says which collections search surfaces.
// [github.com/habitat-network/habitat/internal/searchconfig.Store] implements
// it.
type CollectionSource interface {
	// Defaults returns the collections included for every space.
	Defaults() []syntax.NSID
	// Collections returns the collections org's admins configured.
	Collections(ctx context.Context, org syntax.DID) ([]syntax.NSID, error)
}

// Match is one search result: the record as the spaces store holds it now,
// with the snippet the index matched.
type Match struct {
	URI     habitat_syntax.SpaceRecordURI
	Record  spaces.Record
	Snippet string
}

// Page is one page of matches.
type Page struct {
	Matches []Match
	// Cursor is passed as [Query.Cursor] to fetch the next page; empty when
	// there are no more matches.
	Cursor string
}

// Searcher answers searches on behalf of a caller: it resolves the caller's
// [Reader], so the index only matches what they may read, and returns
// records from the spaces store rather than the index.
type Searcher struct {
	index       Index
	communities CommunitySource
	records     RecordGetter
	collections CollectionSource
	everyone    syntax.DID
}

// SearcherOption configures a [Searcher].
type SearcherOption func(*Searcher)

// WithCollections limits results to the collections src surfaces: its
// defaults, and those the org being searched configured. Queries must then
// name that org in [Query.Org]. Without it a Searcher returns every
// collection from every org.
func WithCollections(src CollectionSource) SearcherOption {
	return func(s *Searcher) { s.collections = src }
}

// WithEveryoneOrg also searches the records of the everyone org, the default
// org every user belongs to, in the same query as the org being searched. Its
// collections are limited the same way as any org's.
func WithEveryoneOrg(did syntax.DID) SearcherOption {
	return func(s *Searcher) { s.everyone = did }
}

// NewSearcher returns a Searcher over index, resolving callers' community
// roles with communities and loading matched records from records.
func NewSearcher(
	index Index,
	communities CommunitySource,
	records RecordGetter,
	opts ...SearcherOption,
) *Searcher {
	s := &Searcher{index: index, communities: communities, records: records}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ErrOrgRequired is returned by a [Searcher] limited to configured
// collections for a query that names no org.
var ErrOrgRequired = errors.New("search requires an org")

// Search runs q as caller, over every space they may read, narrowed to
// q.Spaces when set and limited by q.ReadLimit. A space caller can't read
// finds nothing rather than failing, so it can't be told apart from one with
// no matches.
func (s *Searcher) Search(ctx context.Context, caller syntax.DID, q Query) (_ Page, err error) {
	ctx, done := s.startSearch(ctx, "reader", q, telemetry.EndUser(caller))
	defer func() { done(err) }()
	reader, err := s.reader(ctx, caller)
	if err != nil {
		return Page{}, err
	}
	q.Reader = &reader
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.Int("habitat.search.reader.community_roles", len(reader.CommunityRoles)),
	)
	page, err := s.scoped(ctx, q, !q.OrgOnly)
	if err != nil || q.ReadLimit == nil {
		return page, err
	}
	self := q.ReadSelf
	if self == "" {
		self = caller
	}
	page.Matches, err = withinLimit(ctx, self, q.ReadLimit, page.Matches)
	if err != nil {
		return Page{}, err
	}
	return page, nil
}

// withinLimit keeps the matches limit covers: every repo of a space it reads
// all of, and self's repo of one it reads only that of. The cursor still
// continues past the matches it drops.
func withinLimit(
	ctx context.Context, self syntax.DID, limit ReadLimit, matches []Match,
) ([]Match, error) {
	access := make(map[habitat_syntax.SpaceURI]scope.Read)
	kept := make([]Match, 0, len(matches))
	for _, m := range matches {
		space := m.URI.SpaceURI()
		read, ok := access[space]
		if !ok {
			var err error
			if read, err = limit.ReadAccess(ctx, space); err != nil {
				return nil, fmt.Errorf("check read limit: %w", err)
			}
			access[space] = read
		}
		if read == scope.ReadAll || read == scope.ReadSelf && m.URI.Repo() == self {
			kept = append(kept, m)
		}
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.Int("habitat.search.limited_matches", len(matches)-len(kept)),
	)
	return kept, nil
}

// SearchSpaces runs q over q.Spaces without checking who may read them, for
// callers that have already authorized them, such as with a space
// credential.
func (s *Searcher) SearchSpaces(ctx context.Context, q Query) (_ Page, err error) {
	ctx, done := s.startSearch(ctx, "spaces", q)
	defer func() { done(err) }()
	q.Reader = nil
	if q.Org == "" && len(q.Spaces) == 1 {
		q.Org = q.Spaces[0].SpaceAuthority()
	}
	return s.scoped(ctx, q, false)
}

// startSearch starts the span of a search in mode, and returns the function
// that ends it and records its duration, given the search's error.
func (s *Searcher) startSearch(
	ctx context.Context,
	mode string,
	q Query,
	attrs ...attribute.KeyValue,
) (context.Context, func(error)) {
	start := time.Now()
	attrs = append(attrs,
		modeKey.String(mode),
		attribute.Int("habitat.search.spaces", len(q.Spaces)),
		attribute.Int("habitat.search.limit", q.Limit),
		attribute.Bool("habitat.search.continued", q.Cursor != ""),
	)
	if q.Org != "" {
		attrs = append(attrs, telemetry.OrgKey.String(q.Org.String()))
	}
	if len(q.Spaces) == 1 {
		attrs = append(attrs, telemetry.Space(q.Spaces[0]))
	}
	ctx, span := tracer.Start(ctx, "search.Searcher "+mode, trace.WithAttributes(attrs...))
	return ctx, func(err error) {
		getMetrics().query.Record(ctx, secondsSince(start),
			metric.WithAttributes(modeKey.String(mode), outcome(err)))
		telemetry.End(span, err)
	}
}

// scoped runs q limited to the collections surfaced for q.Org: the defaults
// plus those its admins configured. A collection filter in q narrows that
// further. With includeEveryone, the everyone org's records are searched too,
// within its own collections.
func (s *Searcher) scoped(ctx context.Context, q Query, includeEveryone bool) (Page, error) {
	if s.collections == nil {
		return s.search(ctx, q)
	}
	if q.Org == "" {
		return Page{}, ErrOrgRequired
	}
	allowed, err := s.allowedCollections(ctx, q.Org, q.Collections)
	if err != nil {
		return Page{}, err
	}
	var also []Scope
	if includeEveryone && s.everyone != "" && s.everyone != q.Org {
		everyone, err := s.allowedCollections(ctx, s.everyone, q.Collections)
		if err != nil {
			return Page{}, err
		}
		if len(everyone) > 0 {
			also = []Scope{{Org: s.everyone, Collections: everyone}}
		}
	}
	if len(allowed) == 0 {
		if len(also) == 0 {
			return Page{}, nil
		}
		// Only the everyone org has anything to search: make it the primary
		// scope.
		q.Org, q.Collections = also[0].Org, also[0].Collections
		return s.search(ctx, q)
	}
	q.Collections = allowed
	q.Also = also
	return s.search(ctx, q)
}

// allowedCollections returns the collections surfaced for org: the defaults
// plus those its admins configured, narrowed to filter when set.
func (s *Searcher) allowedCollections(
	ctx context.Context,
	org syntax.DID,
	filter []syntax.NSID,
) ([]syntax.NSID, error) {
	configured, err := s.collections.Collections(ctx, org)
	if err != nil {
		return nil, fmt.Errorf("list search collections: %w", err)
	}
	allowed := append(s.collections.Defaults(), configured...)
	if len(filter) > 0 {
		allowed = slices.DeleteFunc(allowed, func(c syntax.NSID) bool {
			return !slices.Contains(filter, c)
		})
	}
	return allowed, nil
}

// reader returns caller's principals: themselves, and their roles in each
// group they belong to. Readers granted through spaceRelations are
// already flattened to users in the index.
func (s *Searcher) reader(ctx context.Context, caller syntax.DID) (Reader, error) {
	reader := Reader{Users: []syntax.DID{caller}}
	memberSpaces, err := s.communities.MemberSpaces(ctx, caller)
	if err != nil {
		return Reader{}, fmt.Errorf("list groups: %w", err)
	}
	for _, members := range memberSpaces {
		group := members.SpaceAuthority()
		roles, err := s.communities.MemberRoles(ctx, group, caller)
		if err != nil {
			return Reader{}, fmt.Errorf("get group roles: %w", err)
		}
		for _, role := range roles {
			reader.CommunityRoles = append(reader.CommunityRoles,
				CommunityRole{Community: group, Role: string(role)})
		}
	}
	return reader, nil
}

func (s *Searcher) search(ctx context.Context, q Query) (Page, error) {
	result, err := s.index.Search(ctx, q)
	if err != nil {
		return Page{}, fmt.Errorf("search index: %w", err)
	}
	uris := make([]habitat_syntax.SpaceRecordURI, len(result.Hits))
	for i, hit := range result.Hits {
		uris[i] = hit.URI
	}
	records, err := s.records.GetRecords(ctx, uris)
	if err != nil {
		return Page{}, fmt.Errorf("get matched records: %w", err)
	}
	byURI := make(map[habitat_syntax.SpaceRecordURI]spaces.Record, len(records))
	for _, rec := range records {
		uri := habitat_syntax.ConstructSpaceRecordURI(
			rec.Space,
			rec.Owner,
			rec.Collection,
			rec.Rkey,
		)
		byURI[uri] = rec
	}
	// The index trails the store, so a hit can name a record deleted since it
	// was indexed. Drop those: a page can come back short, but the cursor
	// still continues past them.
	page := Page{Cursor: result.Cursor}
	for _, hit := range result.Hits {
		rec, ok := byURI[hit.URI]
		if !ok {
			continue
		}
		page.Matches = append(page.Matches, Match{URI: hit.URI, Record: rec, Snippet: hit.Snippet})
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.Int("habitat.search.hits", len(result.Hits)),
		attribute.Int("habitat.search.matches", len(page.Matches)),
		attribute.Int("habitat.search.stale_hits", len(result.Hits)-len(page.Matches)),
	)
	return page, nil
}
