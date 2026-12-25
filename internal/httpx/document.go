package httpx

import (
	"net/http"
	"time"
)

const (
	documentTimeout = 10 * time.Second
	// maxDocumentSize is far more than client metadata or a JWKS needs.
	maxDocumentSize = 256 << 10
)

// NewDocumentClient returns a client for fetching small documents, such as
// OAuth client metadata, from hosts that callers choose. It uses base's
// transport, so base decides which addresses it can reach (see
// NewPublicClient).
//
// A request takes at most 10 seconds, a redirect is returned rather than
// followed, and reading more than 256 KiB of a response body is an error.
func NewDocumentClient(base *http.Client) *http.Client {
	transport := base.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &http.Client{
		Transport: limitedTransport{transport},
		Timeout:   documentTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// limitedTransport makes reading more than maxDocumentSize of a response body
// an error.
type limitedTransport struct {
	next http.RoundTripper
}

func (t limitedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, maxDocumentSize)
	return resp, nil
}
