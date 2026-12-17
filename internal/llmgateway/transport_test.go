package llmgateway

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStripAuthRemovesCallerCredentials(t *testing.T) {
	var got *http.Request
	next := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = r
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	})
	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost,
		"https://example.com/v1/models/m:generate?key=placeholder&alt=sse", http.NoBody,
	)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer placeholder")
	req.Header.Set("X-Api-Key", "placeholder")
	req.Header.Set("X-Goog-Api-Key", "placeholder")
	req.Header.Set("Content-Type", "application/json")

	resp, err := stripAuth(next).RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Empty(t, got.Header.Get("Authorization"))
	require.Empty(t, got.Header.Get("X-Api-Key"))
	require.Empty(t, got.Header.Get("X-Goog-Api-Key"))
	require.False(t, got.URL.Query().Has("key"))
	// Everything else is kept.
	require.Equal(t, "sse", got.URL.Query().Get("alt"))
	require.Equal(t, "application/json", got.Header.Get("Content-Type"))
	// The caller's request is not modified.
	require.Equal(t, "Bearer placeholder", req.Header.Get("Authorization"))
	require.True(t, req.URL.Query().Has("key"))
}
