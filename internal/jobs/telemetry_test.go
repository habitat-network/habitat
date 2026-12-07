package jobs

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metricsdk "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/db/testutil"
)

// TestQueueTelemetry checks that inserting and working a job reports spans
// and metrics to the queue's OpenTelemetry providers, with the work span
// linked to the span its job was inserted under.
func TestQueueTelemetry(t *testing.T) {
	ctx := t.Context()
	gdb := testutil.NewDB(t)
	require.NoError(t, Migrate(ctx, gdb))

	spans := tracetest.NewSpanRecorder()
	tp := tracesdk.NewTracerProvider(tracesdk.WithSpanProcessor(spans))
	reader := metricsdk.NewManualReader()
	mp := metricsdk.NewMeterProvider(metricsdk.WithReader(reader))

	worker := &pingWorker{worked: make(chan string, 1)}
	q, err := New(gdb,
		WithPollInterval(200*time.Millisecond),
		WithTracerProvider(tp),
		WithMeterProvider(mp),
	)
	require.NoError(t, err)
	AddWorker(q, worker)

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- q.Run(runCtx) }()

	parentCtx, parent := tp.Tracer("test").Start(ctx, "write")
	require.NoError(t, gdb.Transaction(func(tx *gorm.DB) error {
		_, err := q.InsertTx(parentCtx, tx, pingArgs{Name: "traced"}, nil)
		return err
	}))
	parent.End()

	select {
	case <-worker.worked:
	case <-time.After(10 * time.Second):
		t.Fatal("job was not worked")
	}
	// Stopping waits for the work span to end.
	stop()
	require.ErrorIs(t, <-done, context.Canceled)

	var insert, work tracesdk.ReadOnlySpan
	for _, s := range spans.Ended() {
		switch {
		case strings.HasPrefix(s.Name(), "river.insert"):
			insert = s
		case s.Name() == "river.work/jobs_test_ping":
			work = s
		}
	}
	require.NotNil(t, insert, "insert span")
	require.Equal(t, parent.SpanContext().SpanID(), insert.Parent().SpanID())
	require.NotNil(t, work, "work span")
	require.NotEmpty(t, work.Links())
	require.Equal(t, parent.SpanContext().TraceID(), work.Links()[0].SpanContext.TraceID())

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	var names []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			names = append(names, m.Name)
		}
	}
	require.Contains(t, names, "river.work_count")
	require.Contains(t, names, "river.insert_count")
}

// TestDefaultLoggerFollowsDefault checks that DefaultLogger logs to the
// slog.Default in place when it logs, not when it was made.
func TestDefaultLoggerFollowsDefault(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	logger := DefaultLogger().With("component", "river").WithGroup("job")

	var out strings.Builder
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	logger.InfoContext(t.Context(), "worked", "id", 1)

	require.Contains(t, out.String(), "msg=worked")
	require.Contains(t, out.String(), "component=river")
	require.Contains(t, out.String(), "job.id=1")
}
