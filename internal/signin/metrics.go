package signin

import (
	"context"

	"go.opentelemetry.io/otel/metric"
)

type metrics struct {
	signInCtr  metric.Int64Counter
	signOutCtr metric.Int64Counter
}

func newMetrics(meter metric.Meter) (*metrics, error) {
	signInCtr, err := meter.Int64Counter(
		"oauth.session.sign_in",
		metric.WithUnit("Item"),
		metric.WithDescription("counts people signing in to a browser session"),
	)
	if err != nil {
		return nil, err
	}

	signOutCtr, err := meter.Int64Counter(
		"oauth.session.sign_out",
		metric.WithUnit("Item"),
		metric.WithDescription("counts sign-outs from a browser session"),
	)
	if err != nil {
		return nil, err
	}

	return &metrics{signInCtr: signInCtr, signOutCtr: signOutCtr}, nil
}

func (m *metrics) signIn(ctx context.Context) {
	m.signInCtr.Add(ctx, 1)
}

func (m *metrics) signOut(ctx context.Context) {
	m.signOutCtr.Add(ctx, 1)
}
