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

// testMeter is the meter of this package's metrics in tests.
const testMeter = "authorize"

// Dashboards read these counters by name and reason.
func TestFailuresAreCountedByReason(t *testing.T) {
	reader := metric.NewManualReader()
	m, err := newMetrics(metric.NewMeterProvider(metric.WithReader(reader)).Meter(testMeter))
	require.NoError(t, err)
	ctx := t.Context()

	m.authorizeErr(ctx, errors.New("down"), "begin_login")
	m.callbackErr(ctx, errors.New("down"), "save_proof")
	// The person left, which is no failure of pear's.
	m.authorizeErr(ctx, fmt.Errorf("resolve: %w", context.Canceled), "begin_login")
	m.callbackErr(ctx, fmt.Errorf("resolve: %w", context.Canceled), "save_proof")

	require.Equal(t, map[string]int64{
		"oauth.authorize.err begin_login": 1,
		"oauth.callback.err save_proof":   1,
	}, countsOf(t, reader))
}

// countsOf returns what reader's counters hold, by name and reason. It leaves
// out package signin's, which add to some of the same.
func countsOf(t *testing.T, reader metric.Reader) map[string]int64 {
	t.Helper()
	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &got))
	counts := map[string]int64{}
	for _, scope := range got.ScopeMetrics {
		if scope.Scope.Name != testMeter {
			continue
		}
		for _, counter := range scope.Metrics {
			sum, ok := counter.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, point := range sum.DataPoints {
				name := counter.Name
				if reason, ok := point.Attributes.Value("reason"); ok {
					name += " " + reason.AsString()
				}
				counts[name] += point.Value
			}
		}
	}
	return counts
}

// Every sign-in started for a person counts once, and every code once.
func TestSuccessesAreCountedOnce(t *testing.T) {
	reader := metric.NewManualReader()
	f := newBrowserFixtureWith(t, pearSetup{
		meter: metric.NewMeterProvider(metric.WithReader(reader)).Meter(testMeter),
	})
	b := newTestBrowser(t, f.srv)
	start := f.par(t, f.newFlow("client-state"))
	consent := b.get(start)
	require.Equal(t, consentPath, consent.url.Path, consent.body)
	require.Equal(t, map[string]int64{"oauth.authorize.success": 1}, countsOf(t, reader))

	b.get(start) // signed in already
	approveRequest(t, b, requestOf(t, consent.url))

	require.Equal(t, map[string]int64{
		"oauth.authorize.success": 1, "oauth.callback.success": 1,
	}, countsOf(t, reader))
}

func TestFositeErrReason(t *testing.T) {
	require.Equal(t, "invalid_scope", fositeErrReason(fosite.ErrInvalidScope))
	require.Equal(t, "unknown", fositeErrReason(errors.New("down")))
}
