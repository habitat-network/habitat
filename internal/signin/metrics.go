package signin

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type metrics struct {
	signInCtr  metric.Int64Counter
	signOutCtr metric.Int64Counter

	callbackErrCtr     metric.Int64Counter
	callbackSuccessCtr metric.Int64Counter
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

	// Package authorize registers these two as well. With one meter, both add to
	// the same counters.
	callbackErrCtr, err := meter.Int64Counter(
		"oauth.callback.err",
		metric.WithUnit("Item"),
		metric.WithDescription("counts errors in OAuth /callback implementation"),
	)
	if err != nil {
		return nil, err
	}

	callbackSuccessCtr, err := meter.Int64Counter(
		"oauth.callback.success",
		metric.WithUnit("Item"),
		metric.WithDescription("counts successes in OAuth /callback implementation"),
	)
	if err != nil {
		return nil, err
	}

	return &metrics{
		signInCtr:          signInCtr,
		signOutCtr:         signOutCtr,
		callbackErrCtr:     callbackErrCtr,
		callbackSuccessCtr: callbackSuccessCtr,
	}, nil
}

func (m *metrics) signIn(ctx context.Context) {
	m.signInCtr.Add(ctx, 1)
}

func (m *metrics) signOut(ctx context.Context) {
	m.signOutCtr.Add(ctx, 1)
}

func (m *metrics) callbackErr(ctx context.Context, err error, reason string) {
	if errors.Is(err, context.Canceled) {
		return
	}
	m.callbackErrCtr.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
}

func (m *metrics) callbackSuccess(ctx context.Context) {
	m.callbackSuccessCtr.Add(ctx, 1)
}
