package authorize

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Dashboards read these counters by name and reason.
func TestFailuresAreCountedByReason(t *testing.T) {
	reader := metric.NewManualReader()
	m, err := newMetrics(metric.NewMeterProvider(metric.WithReader(reader)).Meter("test"))
	require.NoError(t, err)
	ctx := t.Context()

	m.authorizeErr(ctx, errors.New("down"), "begin_login")
	m.callbackErr(ctx, errors.New("down"), "parse_did")
	// The person left, which is no failure of pear's.
	m.authorizeErr(ctx, fmt.Errorf("resolve: %w", context.Canceled), "begin_login")
	m.callbackErr(ctx, fmt.Errorf("resolve: %w", context.Canceled), "parse_did")

	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &got))
	require.Len(t, got.ScopeMetrics, 1)
	counts := map[string]int64{}
	for _, counter := range got.ScopeMetrics[0].Metrics {
		sum, ok := counter.Data.(metricdata.Sum[int64])
		require.True(t, ok)
		for _, point := range sum.DataPoints {
			reason, _ := point.Attributes.Value("reason")
			counts[counter.Name+" "+reason.AsString()] += point.Value
		}
	}
	require.Equal(t, map[string]int64{
		"oauth.authorize.err begin_login": 1,
		"oauth.callback.err parse_did":    1,
	}, counts)
}

func TestFositeErrReason(t *testing.T) {
	require.Equal(t, "invalid_scope", fositeErrReason(fosite.ErrInvalidScope))
	require.Equal(t, "unknown", fositeErrReason(errors.New("down")))
}
