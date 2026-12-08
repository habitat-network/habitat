package httpx

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWriteJSON_Success(t *testing.T) {
	w := httptest.NewRecorder()
	WriteJSON(t.Context(), w, http.StatusOK, map[string]string{"foo": "bar"})
	require.Equal(t, "application/json", w.Header().Get("Content-Type"))
	require.JSONEq(t, `{"foo":"bar"}`, w.Body.String())
	require.Equal(t, http.StatusOK, w.Code)
}

func TestWriteInvalidRequest(t *testing.T) {
	w := httptest.NewRecorder()
	WriteInvalidRequest(t.Context(), w, "foo", fmt.Errorf("bar"))
	require.JSONEq(t, `{"error":"InvalidRequest", "message":"foo"}`, w.Body.String())
}

func TestWriteSpaceNotFound(t *testing.T) {
	w := httptest.NewRecorder()
	WriteSpaceNotFound(t.Context(), w, fmt.Errorf("foo"))
	require.JSONEq(t, `{"error":"SpaceNotFound"}`, w.Body.String())
}

func TestWriteNotSupported(t *testing.T) {
	w := httptest.NewRecorder()
	WriteNotSupported(t.Context(), w, "foo")
	require.JSONEq(t, `{"error":"NotSupported", "message":"foo"}`, w.Body.String())
}

func TestWriteRepoNotFound(t *testing.T) {
	w := httptest.NewRecorder()
	WriteRepoNotFound(t.Context(), w, fmt.Errorf("foo"))
	require.JSONEq(t, `{"error":"RepoNotFound"}`, w.Body.String())
}

func TestWriteUnauthorized(t *testing.T) {
	w := httptest.NewRecorder()
	WriteUnauthorized(t.Context(), w, "foo", fmt.Errorf("bar"))
	require.JSONEq(t, `{"error":"Unauthorized", "message":"foo"}`, w.Body.String())
}

func TestWriteServerError(t *testing.T) {
	w := httptest.NewRecorder()
	WriteServerError(t.Context(), w, fmt.Errorf("foo"))
	require.JSONEq(t, `{"error":"ServerError", "message":"foo"}`, w.Body.String())
}

// errorResponse serves handler from a real net/http server, behind a
// middleware that sets a response header as the CORS middleware does, and
// returns its status, content type and body.
//
// It has to be a real server: once a handler has called w.Header(), net/http
// freezes the headers at WriteHeader. A test reading the live Header() map of
// an httptest.ResponseRecorder sees a header set after that all the same.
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

func TestWriteErrorSetsJSONContentType(t *testing.T) {
	t.Run("after another header was set", func(t *testing.T) {
		status, contentType, body := errorResponse(t, func(w http.ResponseWriter, r *http.Request) {
			WriteError(r.Context(), w, "SpaceNotFound", "", http.StatusBadRequest)
		})
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, "application/json", contentType)
		require.JSONEq(t, `{"error":"SpaceNotFound"}`, body)
	})

	t.Run("over a content type set for the success response", func(t *testing.T) {
		status, contentType, _ := errorResponse(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/did+ld+json")
			WriteError(r.Context(), w, "ServerError", "boom", http.StatusInternalServerError)
		})
		require.Equal(t, http.StatusInternalServerError, status)
		require.Equal(t, "application/json", contentType)
	})
}
