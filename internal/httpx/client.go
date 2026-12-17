package httpx

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// NewClient returns an *http.Client instrumented with OpenTelemetry: each
// outbound request gets a span and client metrics recorded against the global
// tracer/meter providers (see internal/telemetry). It wraps http.DefaultTransport,
// so every client returned shares the process-wide connection pool.
func NewClient() *http.Client {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		return &http.Client{Transport: Instrument(base)}
	}
	return &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}
}

// Transport is an instrumented RoundTripper that exposes the *http.Transport
// it wraps, so a caller can derive a transport with the same dialing rules
// (for example, one that presents a client certificate).
type Transport struct {
	rt   http.RoundTripper
	base *http.Transport
}

// Instrument wraps base with OpenTelemetry instrumentation.
func Instrument(base *http.Transport) *Transport {
	return &Transport{rt: otelhttp.NewTransport(base), base: base}
}

// RoundTrip sends req through the instrumented transport.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.rt.RoundTrip(req)
}

// Base returns the wrapped transport. Callers must not modify it; Clone it.
func (t *Transport) Base() *http.Transport { return t.base }

// CloseIdleConnections closes the wrapped transport's idle connections.
func (t *Transport) CloseIdleConnections() { t.base.CloseIdleConnections() }
