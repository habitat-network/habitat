package oauthserver

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type metrics struct {
	// authorize
	authorizeErrCtr     metric.Int64Counter
	authorizeSuccessCtr metric.Int64Counter

	// callback
	callbackErrCtr     metric.Int64Counter
	callbackSuccessCtr metric.Int64Counter

	// HandleToken
	refreshTokenRequestCtr metric.Int64Counter

	// browser sessions
	sessionSignInCtr  metric.Int64Counter
	sessionSignOutCtr metric.Int64Counter
}

func newMetrics(meter metric.Meter) (*metrics, error) {
	authorizeErrCtr, err := meter.Int64Counter(
		"oauth.authorize.err",
		metric.WithUnit("Item"),
		metric.WithDescription("counts errors in OAuth /authorize implementation"),
	)
	if err != nil {
		return nil, err
	}

	authorizeSuccessCtr, err := meter.Int64Counter(
		"oauth.authorize.success",
		metric.WithUnit("Item"),
		metric.WithDescription("counts successes in OAuth /authorize implementation"),
	)
	if err != nil {
		return nil, err
	}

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

	refreshTokenRequestCtr, err := meter.Int64Counter(
		"oauth.refresh_token.request",
		metric.WithUnit("Item"),
		metric.WithDescription("counts request to refresh an OAuth token with habitat"),
	)
	if err != nil {
		return nil, err
	}

	sessionSignInCtr, err := meter.Int64Counter(
		"oauth.session.sign_in",
		metric.WithUnit("Item"),
		metric.WithDescription("counts people signing in to a browser session"),
	)
	if err != nil {
		return nil, err
	}

	sessionSignOutCtr, err := meter.Int64Counter(
		"oauth.session.sign_out",
		metric.WithUnit("Item"),
		metric.WithDescription("counts sign-outs from a browser session"),
	)
	if err != nil {
		return nil, err
	}

	return &metrics{
		authorizeErrCtr:        authorizeErrCtr,
		authorizeSuccessCtr:    authorizeSuccessCtr,
		callbackErrCtr:         callbackErrCtr,
		callbackSuccessCtr:     callbackSuccessCtr,
		refreshTokenRequestCtr: refreshTokenRequestCtr,
		sessionSignInCtr:       sessionSignInCtr,
		sessionSignOutCtr:      sessionSignOutCtr,
	}, nil
}

func (m *metrics) authorizeErr(ctx context.Context, err error, reason string) {
	if errors.Is(err, context.Canceled) {
		return
	}
	m.authorizeErrCtr.Add(
		ctx,
		1,
		metric.WithAttributeSet(
			attribute.NewSet(
				attribute.String("reason", reason),
			),
		),
	)
}

func (m *metrics) authorizeSuccess(ctx context.Context) {
	m.authorizeSuccessCtr.Add(ctx, 1)
}

func (m *metrics) callbackErr(ctx context.Context, err error, reason string) {
	if errors.Is(err, context.Canceled) {
		return
	}
	m.callbackErrCtr.Add(
		ctx,
		1,
		metric.WithAttributeSet(
			attribute.NewSet(
				attribute.String("reason", reason),
			),
		),
	)
}

func (m *metrics) callbackSuccess() {
	m.callbackSuccessCtr.Add(
		context.Background(),
		1,
	)
}

func (m *metrics) sessionSignIn(ctx context.Context) {
	m.sessionSignInCtr.Add(ctx, 1)
}

//nolint:unused // Nothing signs anyone out yet; the sign-out handler will call it.
func (m *metrics) sessionSignOut(ctx context.Context) {
	m.sessionSignOutCtr.Add(ctx, 1)
}
