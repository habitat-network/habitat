package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/meilisearch/meilisearch-go"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/habitat-network/habitat/internal/telemetry"
)

// Reindexer rebuilds a [Meilisearch] index with new settings. It builds the
// documents and cursors into uid_next and uid_next_cursors, swaps them with
// uid and uid_cursors once they hold every repo up to its head, and deletes
// the old ones. Searches read the old index until the swap, which is atomic,
// so they never see a partial one.
//
// Search jobs that run during the build write to the old index. After the
// swap the reindexer catches the new index up again, from its cursors and
// every space's current audience, so those changes are not lost. A reindex
// stopped part way resumes from uid_next's cursors when run again. Never run two at once: they would build into the
// same index and one would delete it from under the other.
type Reindexer struct {
	client      meilisearch.ServiceManager
	uid         string
	indexOpts   []MeilisearchOption
	indexerOpts []IndexerOption
}

// ReindexerOption configures a [Reindexer].
type ReindexerOption func(*Reindexer)

// WithReindexIndexOptions builds the new index with opts, such as
// [WithEmbedder].
func WithReindexIndexOptions(opts ...MeilisearchOption) ReindexerOption {
	return func(r *Reindexer) { r.indexOpts = append(r.indexOpts, opts...) }
}

// WithReindexIndexerOptions indexes into the new index with opts, such as
// [WithBlobs].
func WithReindexIndexerOptions(opts ...IndexerOption) ReindexerOption {
	return func(r *Reindexer) { r.indexerOpts = append(r.indexerOpts, opts...) }
}

// NewReindexer returns a Reindexer of the index uid on the Meilisearch
// server at host.
func NewReindexer(host, apiKey, uid string, opts ...ReindexerOption) *Reindexer {
	r := &Reindexer{
		client: meilisearch.New(host, meilisearch.WithAPIKey(apiKey)),
		uid:    uid,
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Reindex builds the new index from source and audience, swaps it in,
// catches it up with what changed during the build, and deletes the old one.
func (r *Reindexer) Reindex(
	ctx context.Context,
	source RepoSource,
	audience AudienceSource,
) (err error) {
	next := r.uid + "_next"
	ctx, span := tracer.Start(ctx, "search.Reindex", trace.WithAttributes(
		semconv.DBSystemNameKey.String("meilisearch"),
		semconv.DBCollectionName(r.uid),
	))
	defer func() { telemetry.End(span, err) }()
	start := time.Now()
	idx, err := createMeilisearch(ctx, r.client, next, r.indexOpts...)
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "search: building new index", "index", next)
	if err := NewIndexer(idx, source, audience, r.indexerOpts...).CatchUp(ctx); err != nil {
		return fmt.Errorf("build new index: %w", err)
	}
	if err := r.swap(ctx, next); err != nil {
		return err
	}
	slog.InfoContext(ctx, "search: swapped in new index", "index", r.uid)
	// Search jobs wrote to the old index while this built the new one.
	swapped := newMeilisearchOn(r.client, r.uid, r.indexOpts...)
	if err := NewIndexer(swapped, source, audience, r.indexerOpts...).CatchUp(ctx); err != nil {
		return fmt.Errorf("catch up new index: %w", err)
	}
	for _, uid := range []string{next, next + "_cursors"} {
		if err := r.deleteIndex(ctx, uid); err != nil {
			return err
		}
	}
	slog.InfoContext(ctx, "search: reindex done", "index", r.uid, "took", time.Since(start))
	return nil
}

// swap swaps next and its cursors with the live index and its cursors in one
// atomic task. Where the live index doesn't exist yet, next is renamed to it.
func (r *Reindexer) swap(ctx context.Context, next string) (err error) {
	ctx, span := tracer.Start(ctx, "search.Reindex swap")
	defer func() { telemetry.End(span, err) }()
	var swaps []*meilisearch.SwapIndexesParams
	for _, uid := range []string{r.uid, r.uid + "_cursors"} {
		_, err := r.client.GetIndexWithContext(ctx, uid)
		missing := isNotFound(err)
		if err != nil && !missing {
			return fmt.Errorf("get meilisearch index %s: %w", uid, err)
		}
		swaps = append(swaps, &meilisearch.SwapIndexesParams{
			// With rename, Meilisearch renames the first index to the second.
			Indexes: []string{strings.Replace(uid, r.uid, next, 1), uid},
			Rename:  missing,
		})
	}
	task, err := r.client.SwapIndexesWithContext(ctx, swaps)
	if err != nil {
		return fmt.Errorf("swap meilisearch indexes: %w", err)
	}
	if err := waitTask(ctx, r.client, task); err != nil {
		return fmt.Errorf("swap meilisearch indexes: %w", err)
	}
	return nil
}

// deleteIndex deletes the index uid, if it exists.
func (r *Reindexer) deleteIndex(ctx context.Context, uid string) (err error) {
	ctx, span := tracer.Start(ctx, "search.Reindex delete_index",
		trace.WithAttributes(semconv.DBCollectionName(uid)))
	defer func() { telemetry.End(span, err) }()
	task, err := r.client.DeleteIndexWithContext(ctx, uid)
	if err != nil {
		return fmt.Errorf("delete meilisearch index %s: %w", uid, err)
	}
	err = waitTask(ctx, r.client, task)
	var taskErr *taskError
	if errors.As(err, &taskErr) && taskErr.code == "index_not_found" {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete meilisearch index %s: %w", uid, err)
	}
	return nil
}
