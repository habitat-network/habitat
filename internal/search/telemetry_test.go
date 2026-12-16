package search

import (
	"context"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// recordSpans installs a global tracer provider that records every span, and
// returns its recorder. Package tracers bind to the first global provider, so
// it is installed once per test binary.
var recordSpans = sync.OnceValue(func() *tracetest.SpanRecorder {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	return rec
})

// endedSpans returns the ended spans named name for which match holds.
func endedSpans(
	rec *tracetest.SpanRecorder,
	name string,
	match func(sdktrace.ReadOnlySpan) bool,
) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range rec.Ended() {
		if s.Name() == name && match(s) {
			out = append(out, s)
		}
	}
	return out
}

// reachesTrace reports whether the trace from is, or links back to, the trace
// target, through spans that link to spans of earlier traces: a job's work
// runs in a trace of its own, linked to the span that inserted it.
func reachesTrace(rec *tracetest.SpanRecorder, from, target trace.TraceID, depth int) bool {
	if from == target {
		return true
	}
	if depth == 0 {
		return false
	}
	for _, s := range rec.Ended() {
		if s.SpanContext().TraceID() != from {
			continue
		}
		for _, l := range s.Links() {
			if reachesTrace(rec, l.SpanContext.TraceID(), target, depth-1) {
				return true
			}
		}
	}
	return false
}

// aboutRecord matches spans whose record URI attribute is uri.
func aboutRecord(uri habitat_syntax.SpaceRecordURI) func(sdktrace.ReadOnlySpan) bool {
	return func(s sdktrace.ReadOnlySpan) bool {
		for _, a := range s.Attributes() {
			if a.Key == telemetry.RecordURIKey && a.Value.AsString() == uri.String() {
				return true
			}
		}
		return false
	}
}

func putIn(
	ctx context.Context,
	t *testing.T,
	it *indexerTest,
	space habitat_syntax.SpaceURI,
	rkey string,
) {
	t.Helper()
	_, _, err := it.store.PutRecord(ctx, space, testRepo, testColl, syntax.RecordKey(rkey),
		spaces_testutil.MustMarshalRecord(t, map[string]any{"text": "note " + rkey}))
	require.NoError(t, err)
}

func TestIndexerTracesWritesToTheirIndexing(t *testing.T) {
	rec := recordSpans()
	it := setupIndexer(t)
	testTracer := otel.Tracer("test")
	space := it.space("traced")

	// Each write is indexed by its own job, in a trace of its own, linked to
	// the write through the job that dispatched the write's event.
	for _, rkey := range []string{"k1", "k2"} {
		ctx, request := testTracer.Start(t.Context(), "request "+rkey)
		putIn(ctx, t, it, space, rkey)
		request.End()
		it.drain()

		uri := recordURI(space, rkey)
		writes := endedSpans(rec, "spaces.PutRecord", aboutRecord(uri))
		require.Len(t, writes, 1)
		write := writes[0].SpanContext()
		docs := endedSpans(rec, "search.indexer document", aboutRecord(uri))
		require.Len(t, docs, 1)
		jobs := endedSpans(rec, "search.indexer index_repo", func(s sdktrace.ReadOnlySpan) bool {
			return s.SpanContext().SpanID() == docs[0].Parent().SpanID()
		})
		require.Len(t, jobs, 1)
		job := jobs[0]
		require.Equal(t, trace.SpanKindConsumer, job.SpanKind())
		require.NotEqual(t, write.TraceID(), job.SpanContext().TraceID())
		require.True(t, reachesTrace(rec, job.SpanContext().TraceID(), write.TraceID(), 3))
	}
}
