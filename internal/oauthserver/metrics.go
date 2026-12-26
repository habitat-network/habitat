package oauthserver

import (
	"go.opentelemetry.io/otel/metric"
)

type metrics struct {
	// HandleToken
	refreshTokenRequestCtr metric.Int64Counter
}

func newMetrics(meter metric.Meter) (*metrics, error) {
	refreshTokenRequestCtr, err := meter.Int64Counter(
		"oauth.refresh_token.request",
		metric.WithUnit("Item"),
		metric.WithDescription("counts request to refresh an OAuth token with habitat"),
	)
	if err != nil {
		return nil, err
	}

	return &metrics{refreshTokenRequestCtr: refreshTokenRequestCtr}, nil
}
