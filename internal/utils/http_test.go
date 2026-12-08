package utils

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// errorResponse serves handler from a real net/http server, behind a
// middleware that sets a response header as the CORS middleware does, and
// returns its status, content type and body. net/http freezes the headers at
// WriteHeader once a handler has called w.Header(), which only a real server
// reproduces.
func errorResponse(
	t *testing.T, handler http.HandlerFunc,
) (status int, contentType string, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "Origin")
		handler(w, r)
	}))
	defer srv.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	require.NoError(t, err)
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
}

func TestLogAndHTTPErrorWritesJSON(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"error":    {errors.New("boom"), `{"error":"boom"}`},
		"no error": {nil, `{"error":"unknown error"}`},
	} {
		t.Run(name, func(t *testing.T) {
			status, contentType, body := errorResponse(
				t,
				func(w http.ResponseWriter, r *http.Request) {
					LogAndHTTPError(r.Context(), w, tc.err, "debug", http.StatusBadRequest)
				},
			)
			require.Equal(t, http.StatusBadRequest, status)
			require.Equal(t, "application/json", contentType)
			require.JSONEq(t, tc.want, body)
		})
	}
}

func TestWriteHTTPErrorWritesJSON(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"error":    {errors.New("boom"), `{"error":"boom"}`},
		"no error": {nil, `{"error":"unknown error"}`},
	} {
		t.Run(name, func(t *testing.T) {
			status, contentType, body := errorResponse(
				t,
				func(w http.ResponseWriter, _ *http.Request) {
					WriteHTTPError(w, tc.err, http.StatusForbidden)
				},
			)
			require.Equal(t, http.StatusForbidden, status)
			require.Equal(t, "application/json", contentType)
			require.JSONEq(t, tc.want, body)
		})
	}
}
