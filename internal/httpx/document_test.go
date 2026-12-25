package httpx

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDocumentClient(t *testing.T) {
	const limit = 256 << 10
	mux := http.NewServeMux()
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	targetRequested := false
	mux.HandleFunc("/target", func(http.ResponseWriter, *http.Request) { targetRequested = true })
	mux.HandleFunc("/largest", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("a", limit))
	})
	mux.HandleFunc("/too-large", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("a", limit+1))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	get := func(t *testing.T, path string) (status int, body []byte, readErr error) {
		t.Helper()
		req, err := http.NewRequestWithContext(
			t.Context(), http.MethodGet, ts.URL+path, http.NoBody,
		)
		require.NoError(t, err)
		resp, err := NewDocumentClient(ts.Client()).Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, readErr = io.ReadAll(resp.Body)
		return resp.StatusCode, body, readErr
	}

	t.Run("returns a redirect without following it", func(t *testing.T) {
		status, _, err := get(t, "/moved")
		require.NoError(t, err)
		require.Equal(t, http.StatusFound, status)
		require.False(t, targetRequested)
	})

	t.Run("reads a body at the limit whole", func(t *testing.T) {
		_, body, err := get(t, "/largest")
		require.NoError(t, err)
		require.Len(t, body, limit)
	})

	t.Run("errors on a body past the limit", func(t *testing.T) {
		_, _, err := get(t, "/too-large")
		require.Error(t, err)
	})
}
