package authorize

import (
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/oauthserver"
)

// serveWeb serves res through a one-route web.Kernel, as the browser routes
// do, and returns what a client receives.
func serveWeb(
	t *testing.T,
	req *http.Request,
	res func(r *web.Request) *web.Response,
) *http.Response {
	t.Helper()
	rt := routing.New()
	rt.Any("/", res)
	h, err := rt.Handler()
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	(&web.Kernel{Config: config.Default(), Handler: h}).ServeHTTP(rec, req)
	return rec.Result()
}

// What oauthserver decides must reach the browser as fosite's own writers would
// send it.
func TestRespond(t *testing.T) {
	provider := &fosite.Fosite{Config: &fosite.Config{}}
	redirect, err := url.Parse("https://client.example/cb")
	require.NoError(t, err)
	rfc := fosite.ErrInvalidRequest.WithHint("PKCE is required.")

	for name, tt := range map[string]struct {
		answer oauthserver.Answer
		write  func(w http.ResponseWriter)
	}{
		"redirect": {
			answer: oauthserver.Answer{Location: redirect.String()},
			write: func(w http.ResponseWriter) {
				ar := fosite.NewAuthorizeRequest()
				ar.RedirectURI = redirect
				provider.WriteAuthorizeResponse(t.Context(), w, ar, fosite.NewAuthorizeResponse())
			},
		},
		"error with nowhere to go": {
			answer: oauthserver.Answer{Error: rfc},
			write: func(w http.ResponseWriter) {
				provider.WriteAuthorizeError(t.Context(), w, fosite.NewAuthorizeRequest(), rfc)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tt.write(rec)
			want := rec.Result()

			got := serveWeb(t, httptest.NewRequest(http.MethodGet, "/", http.NoBody),
				func(*web.Request) *web.Response { return respond(tt.answer) })
			defer func() { _ = got.Body.Close() }()

			require.Equal(t, want.StatusCode, got.StatusCode)
			for _, h := range []string{"Location", "Cache-Control", "Pragma"} {
				require.Equal(t, want.Header.Get(h), got.Header.Get(h), h)
			}
			if tt.answer.Error == nil {
				return
			}
			require.Equal(t, mediaType(t, want), mediaType(t, got))
			var wantBody, gotBody map[string]any
			require.NoError(t, json.NewDecoder(want.Body).Decode(&wantBody))
			require.NoError(t, json.NewDecoder(got.Body).Decode(&gotBody))
			require.Equal(t, wantBody, gotBody)
		})
	}
}

func mediaType(t *testing.T, res *http.Response) string {
	t.Helper()
	mt, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	require.NoError(t, err)
	return mt
}

func TestLeaveUsesInertiaLocation(t *testing.T) {
	const loc = "https://client.example/cb?code=abc"
	handler := func(*web.Request) *web.Response {
		return leave(loc)
	}

	t.Run("inertia visit", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		req.Header.Set("X-Inertia", "true")
		res := serveWeb(t, req, handler)
		defer func() { _ = res.Body.Close() }()
		require.Equal(t, http.StatusConflict, res.StatusCode)
		require.Equal(t, loc, res.Header.Get("X-Inertia-Location"))
	})

	t.Run("plain request", func(t *testing.T) {
		res := serveWeb(t, httptest.NewRequest(http.MethodGet, "/", http.NoBody), handler)
		defer func() { _ = res.Body.Close() }()
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		require.Equal(t, loc, res.Header.Get("Location"))
	})
}

func TestLeaveRefusesRedirects(t *testing.T) {
	for _, loc := range []string{refusedURI, "\tABOUT:callback", "https:/callback"} {
		for _, inertiaVisit := range []string{"", "true"} {
			req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
			req.Header.Set("X-Inertia", inertiaVisit)
			res := serveWeb(t, req, func(*web.Request) *web.Response { return leave(loc) })
			require.NoError(t, res.Body.Close())
			require.Equal(t, http.StatusBadRequest, res.StatusCode)
			require.Empty(t, res.Header.Get("Location"))
			require.Empty(t, res.Header.Get("X-Inertia-Location"))
		}
	}
}
