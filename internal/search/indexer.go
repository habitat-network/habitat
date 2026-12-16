package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/habitat-network/habitat/internal/access"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// RepoSource is the part of [spaces.Store] the [Indexer] reads records from.
type RepoSource interface {
	ListRepoOps(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		after spaces.OpCursor,
		limit int,
	) (spaces.OpsPage, error)
	ListSpaceRepos(ctx context.Context, space habitat_syntax.SpaceURI) ([]syntax.DID, error)
	ListRepoHeads(ctx context.Context) ([]spaces.RepoHead, error)
	CheckSpaceExists(ctx context.Context, uri habitat_syntax.SpaceString) (bool, error)
}

// AudienceSource is who can read a space and which spaces follow it.
// [access.Queries] implements it.
type AudienceSource interface {
	Audience(ctx context.Context, space habitat_syntax.SpaceURI) (access.Audience, error)
	Downstream(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
	) ([]habitat_syntax.SpaceURI, error)
}

const (
	// opsPageSize is how many ops the indexer pulls per ListRepoOps call.
	opsPageSize = 100
	// maxAccessRounds is how many times setting a space's audience reads it
	// again after it moved, before giving up for the job to be retried.
	maxAccessRounds = 3
)

// errAudienceMoving is returned when a space's audience kept changing while
// it was being set.
var errAudienceMoving = errors.New("search: space audience kept changing")

// Indexer keeps an [Index] in step with the records in the spaces store and
// with who may read them. Its methods are the work of the search jobs
// ([AddWorkers]), which River runs after the change that queued them
// commits, possibly at the same time and in any order. So each method reads
// its source again after its last write and goes on if it moved: whatever
// runs last leaves the index at current state.
type Indexer struct {
	index    Index
	source   RepoSource
	audience AudienceSource
	// blobs, when set, supplies the content of blobs records reference; see
	// [WithBlobs].
	blobs BlobSource
}

// IndexerOption configures an [Indexer].
type IndexerOption func(*Indexer)

// NewIndexer returns an Indexer that writes to index, reading records from
// source and audiences from audience.
func NewIndexer(
	index Index,
	source RepoSource,
	audience AudienceSource,
	opts ...IndexerOption,
) *Indexer {
	x := &Indexer{index: index, source: source, audience: audience}
	for _, opt := range opts {
		opt(x)
	}
	return x
}

// run runs a job's work in a span named for its kind.
func run(
	ctx context.Context,
	kind string,
	attrs []attribute.KeyValue,
	work func(ctx context.Context) error,
) (err error) {
	ctx, span := tracer.Start(ctx, "search.indexer "+kind, trace.WithSpanKind(
		trace.SpanKindConsumer), trace.WithAttributes(
		append(attrs, jobKindKey.String(kind))...))
	defer func() { telemetry.End(span, err) }()
	start := time.Now()
	err = work(ctx)
	getMetrics().jobDuration.Record(ctx, secondsSince(start),
		metric.WithAttributes(jobKindKey.String(kind), outcome(err)))
	return err
}

// IndexRepo indexes repo's ops in space from the index's cursor until a read
// comes back empty. It returns at once if the cursor is at or past rev; an
// empty rev always reads.
func (x *Indexer) IndexRepo(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	rev syntax.TID,
) error {
	return run(ctx, "index_repo", []attribute.KeyValue{
		telemetry.Space(space), telemetry.Repo(repo),
	}, func(ctx context.Context) error {
		stored, err := x.index.Cursor(ctx, space, repo)
		if err != nil {
			return err
		}
		// Positions the indexer saved itself, so they are taken as they are.
		cursor := spaces.OpCursor(stored)
		if rev != "" && cursor.Covers(rev) {
			return nil
		}
		return x.indexFrom(ctx, space, repo, cursor)
	})
}

// indexFrom indexes repo's ops in space after cursor, page by page, until a
// page is empty. Documents are written with the audience read before the
// first page that has any; if it moved by the end, the space's audience is
// set again.
func (x *Indexer) indexFrom(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	cursor spaces.OpCursor,
) error {
	var written *Access
	for {
		page, err := x.source.ListRepoOps(ctx, space, repo, cursor, opsPageSize)
		if errors.Is(err, spaces.ErrRevTooFar) && cursor != "" {
			// The cursor is ahead of the repo, which happens when a space is
			// deleted and recreated with the same URI. Start the repo over.
			cursor = ""
			continue
		}
		if err != nil {
			return err
		}
		if len(page.Ops) == 0 {
			break
		}
		if written == nil && hasDocuments(page.Ops) {
			a, err := x.spaceAccess(ctx, space)
			if err != nil {
				return err
			}
			written = &a
		}
		if err := x.apply(ctx, space, repo, page.Ops, written); err != nil {
			return err
		}
		// Save the cursor only after the index write, so a crash in between
		// replays the page rather than skipping it.
		cursor = page.Next
		if err := x.index.SetCursor(
			ctx,
			RepoCursor{Space: space, Repo: repo, Rev: string(cursor)},
		); err != nil {
			return err
		}
	}
	if written == nil {
		return nil
	}
	now, err := x.spaceAccess(ctx, space)
	if err != nil {
		return err
	}
	if sameAccess(now, *written) {
		return nil
	}
	// A refresh that ran while this wrote may have been overwritten.
	return x.setAccess(ctx, space)
}

// RefreshAccess sets the audience of space's documents, and of the documents
// of every space whose access follows space's.
func (x *Indexer) RefreshAccess(ctx context.Context, space habitat_syntax.SpaceURI) error {
	return run(ctx, "refresh_access", []attribute.KeyValue{telemetry.Space(space)},
		func(ctx context.Context) error {
			downstream, err := x.audience.Downstream(ctx, space)
			if err != nil {
				return fmt.Errorf("list downstream spaces: %w", err)
			}
			for _, s := range append([]habitat_syntax.SpaceURI{space}, downstream...) {
				if err := x.setAccess(ctx, s); err != nil {
					return err
				}
			}
			return nil
		})
}

// PurgeSpace removes space's documents and cursors. If a space exists at the
// URI again, as one recreated after the deletion that queued this, its repos
// are then indexed from the beginning.
func (x *Indexer) PurgeSpace(ctx context.Context, space habitat_syntax.SpaceURI) error {
	return run(ctx, "purge_space", []attribute.KeyValue{telemetry.Space(space)},
		func(ctx context.Context) error {
			if err := x.index.DeleteSpace(ctx, space); err != nil {
				return err
			}
			exists, err := x.source.CheckSpaceExists(ctx, space)
			if err != nil || !exists {
				return err
			}
			repos, err := x.source.ListSpaceRepos(ctx, space)
			if err != nil {
				return fmt.Errorf("list space repos: %w", err)
			}
			for _, repo := range repos {
				if err := x.indexFrom(ctx, space, repo, ""); err != nil {
					return err
				}
			}
			return nil
		})
}

// CatchUp brings the index to current state without any job: every repo from
// its cursor, every space's audience, and no space that is gone. A reindex
// runs it to build a new index and again after swapping it in, for the
// changes whose jobs wrote to the old one.
func (x *Indexer) CatchUp(ctx context.Context) error {
	return run(ctx, "catch_up", nil, func(ctx context.Context) error {
		heads, err := x.source.ListRepoHeads(ctx)
		if err != nil {
			return err
		}
		// exists caches whether each space seen still exists. A deleted
		// space's records stay behind as tombstones, so its repos still have
		// heads.
		exists := map[habitat_syntax.SpaceURI]bool{}
		check := func(space habitat_syntax.SpaceURI) (bool, error) {
			if ok, checked := exists[space]; checked {
				return ok, nil
			}
			ok, err := x.source.CheckSpaceExists(ctx, space)
			if err != nil {
				return false, err
			}
			exists[space] = ok
			return ok, nil
		}
		for _, h := range heads {
			ok, err := check(h.Space)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if err := x.IndexRepo(ctx, h.Space, h.Repo, h.Rev); err != nil {
				return err
			}
		}
		for space, ok := range exists {
			if !ok {
				continue
			}
			if err := x.setAccess(ctx, space); err != nil {
				return err
			}
		}
		cursors, err := x.index.Cursors(ctx)
		if err != nil {
			return err
		}
		purged := map[habitat_syntax.SpaceURI]bool{}
		for _, c := range cursors {
			ok, err := check(c.Space)
			if err != nil {
				return err
			}
			if ok || purged[c.Space] {
				continue
			}
			if err := x.index.DeleteSpace(ctx, c.Space); err != nil {
				return err
			}
			purged[c.Space] = true
		}
		return nil
	})
}

// setAccess sets space's documents to its audience, and reads the audience
// again: while it moved, it sets it again, up to maxAccessRounds times.
func (x *Indexer) setAccess(ctx context.Context, space habitat_syntax.SpaceURI) error {
	a, err := x.spaceAccess(ctx, space)
	if err != nil {
		return err
	}
	for range maxAccessRounds {
		if err := x.index.SetSpaceAccess(ctx, space, a); err != nil {
			return err
		}
		now, err := x.spaceAccess(ctx, space)
		if err != nil {
			return err
		}
		if sameAccess(now, a) {
			return nil
		}
		a = now
	}
	return fmt.Errorf("%w: %s", errAudienceMoving, space)
}

// spaceAccess is who may read space's documents.
func (x *Indexer) spaceAccess(ctx context.Context, space habitat_syntax.SpaceURI) (Access, error) {
	audience, err := x.audience.Audience(ctx, space)
	if err != nil {
		return Access{}, fmt.Errorf("read audience: %w", err)
	}
	return accessOf(audience), nil
}

// accessOf is the [Access] of an audience. Roles stay roles, resolved for the
// reader at query time.
func accessOf(audience access.Audience) Access {
	a := Access{Public: audience.Public, Principals: Principals{Users: audience.Users}}
	for _, role := range audience.Roles {
		a.CommunityRoles = append(a.CommunityRoles,
			CommunityRole{Community: role.Group, Role: role.Role})
	}
	return a
}

// sameAccess reports whether a and b grant the same principals.
func sameAccess(a, b Access) bool {
	return a.Public == b.Public && slices.Equal(a.Users, b.Users) &&
		slices.Equal(a.CommunityRoles, b.CommunityRoles)
}

// hasDocuments reports whether ops write a record that gets indexed.
func hasDocuments(ops []spaces.Op) bool {
	for _, op := range ops {
		if op.Value != nil && !habitat_syntax.ReservedCollections.Contains(op.Collection) {
			return true
		}
	}
	return false
}

// apply writes one page of ops to the index, each document readable per
// access. The oplog holds every op, so a page can touch a record more than
// once: only the record's last op in the page is applied. An op that wrote a
// version since replaced has no value and is skipped, since the op that
// replaced it, in this page or a later one, carries the record's state.
func (x *Indexer) apply(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	ops []spaces.Op,
	access *Access,
) error {
	last := map[habitat_syntax.SpaceRecordURI]int{}
	for i, op := range ops {
		if op.Deletes() || op.Value != nil {
			last[habitat_syntax.ConstructSpaceRecordURI(space, repo, op.Collection, op.Rkey)] = i
		}
	}
	var docs []Document
	var deleted []habitat_syntax.SpaceRecordURI
	// revs are the revisions written, by operation, for the lag metric.
	revs := map[string][]syntax.TID{}
	for i, op := range ops {
		if habitat_syntax.ReservedCollections.Contains(op.Collection) {
			continue
		}
		uri := habitat_syntax.ConstructSpaceRecordURI(space, repo, op.Collection, op.Rkey)
		if at, ok := last[uri]; !ok || at != i {
			continue
		}
		doc, ok := x.document(ctx, uri, op, access)
		if !ok {
			deleted = append(deleted, uri)
			revs["delete"] = append(revs["delete"], op.Rev)
			continue
		}
		docs = append(docs, doc)
		revs["put"] = append(revs["put"], op.Rev)
	}
	if err := x.index.Put(ctx, docs...); err != nil {
		return err
	}
	if err := x.index.Delete(ctx, deleted...); err != nil {
		return err
	}
	m := getMetrics()
	for op, rs := range revs {
		set := metric.WithAttributes(operationKey.String(op))
		m.records.Add(ctx, int64(len(rs)), set)
		for _, rev := range rs {
			// A record is searchable once its page is written, so its lag is
			// from its revision's timestamp to now.
			m.indexLag.Record(ctx, secondsSince(rev.Time()), set)
		}
	}
	slog.DebugContext(ctx, "search: indexed repo page",
		"space", space, "repo", repo, "put", len(docs), "deleted", len(deleted),
		"rev", ops[len(ops)-1].Rev)
	return nil
}

// document returns the document of op, the record at uri, in its own span
// so the record's indexing can be found by its URI. It reports false when
// the record is to be deleted from the index instead.
func (x *Indexer) document(
	ctx context.Context,
	uri habitat_syntax.SpaceRecordURI,
	op spaces.Op,
	access *Access,
) (Document, bool) {
	ctx, span := tracer.Start(ctx, "search.indexer document", trace.WithAttributes(
		append(telemetry.Record(uri), telemetry.Rev(op.Rev.String()))...,
	))
	defer span.End()
	if op.Deletes() {
		span.SetAttributes(operationKey.String("delete"))
		return Document{}, false
	}
	text := ExtractText(op.Value)
	// Blob content is part of the record's document, so it keeps the
	// record's access and collection and hydrates as the record.
	blobs := x.blobTexts(ctx, op.Value)
	span.SetAttributes(
		attribute.Int("habitat.search.text_bytes", len(text)),
		attribute.Int("habitat.search.blobs", len(blobs)),
	)
	if text == "" && len(blobs) == 0 {
		// Nothing to search or embed, and embeddings APIs reject empty
		// input. Deleting also drops a version of the record that had text.
		span.SetAttributes(operationKey.String("delete"))
		return Document{}, false
	}
	span.SetAttributes(operationKey.String("put"))
	repo := uri.Repo()
	return Document{
		URI:        uri,
		Space:      uri.SpaceURI(),
		Repo:       repo,
		Collection: op.Collection,
		Rev:        op.Rev,
		Text:       text,
		Blobs:      blobs,
		// Collections will choose these through their search config; until
		// then a record is about its owner, and dated by its own fields.
		Users:  []syntax.DID{repo},
		Date:   recordDate(op.Value),
		Access: *access,
	}, true
}
