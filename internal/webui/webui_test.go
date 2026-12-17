package webui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.laravel.com/inertia"
	"go.laravel.com/routing"
	"go.laravel.com/vite"
	"go.laravel.com/web"

	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
)

const testManifest = `{"src/main.tsx":{"file":"assets/main.js","src":"src/main.tsx","isEntry":true}}`

// testRoutes registers the routes every Kernel test exercises: a page that
// writes to the session, a POST that reads it back, and a page that aborts.
func testRoutes(rt *routing.Router) {
	rt.Get("/ui/login/test", func(r *web.Request) *web.Response {
		r.Session().Put("value", "seen")
		return inertia.Render("login/test", inertia.Props{"x": 1})
	})
	rt.Post("/ui/login/test", func(r *web.Request) *web.Response {
		v, _ := r.Session().Value[string]("value")
		return web.Text(v)
	})
	rt.Get("/ui/login/fail", func(*web.Request) *web.Response {
		return web.Abortf(http.StatusBadRequest, "This sign-in request expired.")
	})
}

// builtPublicDir returns a public directory holding a production build with a
// manifest at ui/.vite/manifest.json.
func builtPublicDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ui", ".vite"), 0o755))
	require.NoError(
		t,
		os.WriteFile(
			filepath.Join(dir, "ui", ".vite", "manifest.json"),
			[]byte(testManifest),
			0o644,
		),
	)
	return dir
}

func newTestUI(t *testing.T, opts Options) *UI {
	t.Helper()
	if opts.Sessions == nil {
		opts.Sessions = KeyvalSessions(keyval_testutil.New(t), 30*time.Minute)
	}
	if opts.Routes == nil {
		opts.Routes = testRoutes
	}
	u, err := New(opts)
	require.NoError(t, err)
	return u
}

func newBuiltUI(t *testing.T) *UI {
	t.Helper()
	return newTestUI(t, Options{PublicDir: builtPublicDir(t)})
}

func serve(h http.Handler, r *http.Request) *http.Response {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Result()
}

func body(t *testing.T, res *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return string(b)
}

// page is the part of an Inertia page object these tests read.
type page struct {
	Component string `json:"component"`
	Version   string `json:"version"`
	Props     struct {
		X     int `json:"x"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"props"`
}

// pageJSON extracts and decodes the Inertia page object from a full HTML
// response.
func pageJSON(t *testing.T, html string) page {
	t.Helper()
	const open = `<script data-page="app" type="application/json">`
	start := strings.Index(html, open)
	require.GreaterOrEqual(t, start, 0, "no page JSON in %q", html)
	rest := html[start+len(open):]
	end := strings.Index(rest, "</script>")
	require.GreaterOrEqual(t, end, 0)
	var p page
	require.NoError(t, json.Unmarshal([]byte(rest[:end]), &p))
	return p
}

func cookieNamed(res *http.Response, name string) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestKernelRendersRootViewWithPageJSON(t *testing.T) {
	u := newBuiltUI(t)

	res := serve(
		u,
		httptest.NewRequest(http.MethodGet, "https://pear.test/ui/login/test", http.NoBody),
	)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Contains(t, res.Header.Get("Content-Type"), "text/html")
	html := body(t, res)
	require.Contains(t, html, `<script data-page="app" type="application/json">`)
	require.Contains(t, html, `"component":"login/test"`)
}

func TestKernelInertiaVisitReturnsJSON(t *testing.T) {
	u := newBuiltUI(t)
	first := serve(
		u,
		httptest.NewRequest(http.MethodGet, "https://pear.test/ui/login/test", http.NoBody),
	)
	defer func() { _ = first.Body.Close() }()
	version := pageJSON(t, body(t, first)).Version

	req := httptest.NewRequest(http.MethodGet, "https://pear.test/ui/login/test", http.NoBody)
	req.Header.Set("X-Inertia", "true")
	req.Header.Set("X-Inertia-Version", version)
	res := serve(u, req)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Contains(t, res.Header.Get("Content-Type"), "application/json")
	var p page
	require.NoError(t, json.Unmarshal([]byte(body(t, res)), &p))
	require.Equal(t, 1, p.Props.X)
}

func TestKernelVersionMismatchForcesReload(t *testing.T) {
	u := newBuiltUI(t)

	req := httptest.NewRequest(http.MethodGet, "https://pear.test/ui/login/test", http.NoBody)
	req.Header.Set("X-Inertia", "true")
	req.Header.Set("X-Inertia-Version", "stale")
	res := serve(u, req)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusConflict, res.StatusCode)
	require.NotEmpty(t, res.Header.Get("X-Inertia-Location"))
}

func TestKernelSessionCookieIsServerSide(t *testing.T) {
	u := newBuiltUI(t)

	res := serve(
		u,
		httptest.NewRequest(http.MethodGet, "https://pear.test/ui/login/test", http.NoBody),
	)
	defer func() { _ = res.Body.Close() }()
	sess := cookieNamed(res, "pear_session")
	require.NotNil(t, sess)
	require.Len(t, sess.Value, 40)
	require.True(t, sess.HttpOnly)
	require.True(t, sess.Secure)
	require.Equal(t, http.SameSiteLaxMode, sess.SameSite)
	require.Equal(t, 1800, sess.MaxAge)

	post := httptest.NewRequest(http.MethodPost, "https://pear.test/ui/login/test", http.NoBody)
	post.Header.Set("Sec-Fetch-Site", "same-origin")
	post.AddCookie(&http.Cookie{Name: sess.Name, Value: sess.Value})
	res = serve(u, post)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, "seen", body(t, res))
}

func TestKernelRejectsCrossSitePost(t *testing.T) {
	u := newBuiltUI(t)

	post := httptest.NewRequest(http.MethodPost, "https://pear.test/ui/login/test", http.NoBody)
	post.Header.Set("Sec-Fetch-Site", "cross-site")
	res := serve(u, post)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusForbidden, res.StatusCode)
}

func TestKernelGarbageSessionCookieStartsFresh(t *testing.T) {
	u := newBuiltUI(t)

	for _, c := range []*http.Cookie{
		{Name: "pear_session", Value: "not-a-real-id"},
		// The gorilla/sessions cookie pear set before it moved to Laravel
		// sessions may still be in browsers.
		{Name: "auth-session", Value: "MTcwMDAwMDAwMHxEdi1CQkFFQ180SUFBUkFCRUFBQV98"},
	} {
		t.Run(c.Name, func(t *testing.T) {
			req := httptest.NewRequest(
				http.MethodGet,
				"https://pear.test/ui/login/test",
				http.NoBody,
			)
			req.AddCookie(c)
			res := serve(u, req)
			defer func() { _ = res.Body.Close() }()
			require.Equal(t, http.StatusOK, res.StatusCode)
		})
	}
}

func TestKernelAbortRendersErrorPage(t *testing.T) {
	u := newBuiltUI(t)

	res := serve(
		u,
		httptest.NewRequest(http.MethodGet, "https://pear.test/ui/login/fail", http.NoBody),
	)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusBadRequest, res.StatusCode)
	require.Contains(t, res.Header.Get("Content-Type"), "text/html")
	p := pageJSON(t, body(t, res))
	require.Equal(t, "Error", p.Component)
	require.Equal(t, "This sign-in request expired.", p.Props.Error.Message)
}

func TestKernelServerErrorHidesMessage(t *testing.T) {
	u := newTestUI(t, Options{PublicDir: builtPublicDir(t), Routes: func(rt *routing.Router) {
		rt.Get("/ui/login/boom", func(*web.Request) *web.Response {
			return web.Abortf(http.StatusInternalServerError, "database password is hunter2")
		})
	}})

	res := serve(
		u,
		httptest.NewRequest(http.MethodGet, "https://pear.test/ui/login/boom", http.NoBody),
	)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusInternalServerError, res.StatusCode)
	p := pageJSON(t, body(t, res))
	require.Equal(t, "Error", p.Component)
	require.Equal(t, "Server Error", p.Props.Error.Message)
}

func TestUIPathsListsRoutes(t *testing.T) {
	u := newBuiltUI(t)

	require.ElementsMatch(t, []string{"/ui/login/test", "/ui/login/fail"}, u.Paths())
}

func TestUIServesBuiltAssets(t *testing.T) {
	dir := builtPublicDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ui", "assets"), 0o755))
	require.NoError(
		t,
		os.WriteFile(filepath.Join(dir, "ui", "assets", "x.js"), []byte("console.log(1)"), 0o644),
	)
	u := newTestUI(t, Options{PublicDir: dir})

	res := serve(
		u,
		httptest.NewRequest(http.MethodGet, "https://pear.test/ui/assets/x.js", http.NoBody),
	)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, "console.log(1)", body(t, res))
}

func TestUIDoesNotListDirectories(t *testing.T) {
	dir := builtPublicDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ui", "assets"), 0o755))
	require.NoError(
		t,
		os.WriteFile(filepath.Join(dir, "ui", "assets", "x.js"), []byte("console.log(1)"), 0o644),
	)
	u := newTestUI(t, Options{PublicDir: dir})

	for _, path := range []string{"/ui/", "/ui/assets/", "/ui/assets"} {
		t.Run(path, func(t *testing.T) {
			res := serve(
				u,
				httptest.NewRequest(http.MethodGet, "https://pear.test"+path, http.NoBody),
			)
			defer func() { _ = res.Body.Close() }()
			require.Equal(t, http.StatusNotFound, res.StatusCode)
		})
	}
}

func TestRootViewWritesManifestTags(t *testing.T) {
	u := newBuiltUI(t)

	res := serve(
		u,
		httptest.NewRequest(http.MethodGet, "https://pear.test/ui/login/test", http.NoBody),
	)
	defer func() { _ = res.Body.Close() }()

	require.Contains(t, body(t, res), `<script type="module" src="/ui/assets/main.js">`)
}

func TestNewFailsWithoutManifest(t *testing.T) {
	_, err := New(Options{
		PublicDir: t.TempDir(),
		Sessions:  KeyvalSessions(keyval_testutil.New(t), 30*time.Minute),
		Routes:    testRoutes,
	})

	require.ErrorIs(t, err, vite.ErrNoManifest)
}

func TestRootViewDevModeLoadsViteClient(t *testing.T) {
	u := newTestUI(t, Options{DevServer: "http://localhost:5173", PublicDir: t.TempDir()})

	res := serve(
		u,
		httptest.NewRequest(http.MethodGet, "https://pear.test/ui/login/test", http.NoBody),
	)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusOK, res.StatusCode)
	html := body(t, res)
	require.Contains(t, html, "/ui/@react-refresh")
	require.Contains(t, html, `/ui/@vite/client`)
	require.Contains(t, html, `/ui/src/main.tsx`)
	require.Equal(t, "dev", pageJSON(t, html).Version)
}

func TestDevModeProxiesUnroutedPaths(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/ui/src/main.tsx", r.URL.Path)
		_, _ = w.Write([]byte("from dev server"))
	}))
	defer upstream.Close()
	u := newTestUI(t, Options{DevServer: upstream.URL})

	res := serve(
		u,
		httptest.NewRequest(http.MethodGet, "https://pear.test/ui/src/main.tsx", http.NoBody),
	)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, "from dev server", body(t, res))
}

func TestNewRejectsInvalidDevServer(t *testing.T) {
	_, err := New(Options{
		DevServer: "://not a url",
		Sessions:  KeyvalSessions(keyval_testutil.New(t), 30*time.Minute),
		Routes:    testRoutes,
	})

	require.Error(t, err)
}

// Behind a TLS-terminating proxy the request reaches pear over plain HTTP with
// X-Forwarded-Proto: https. A validation error's redirect must stay on https,
// or Inertia's XHR from the https page is blocked as mixed content.
func TestKernelInvalidRedirectKeepsForwardedScheme(t *testing.T) {
	proxies, err := web.ParseProxies("*")
	require.NoError(t, err)
	u := newTestUI(
		t,
		Options{PublicDir: builtPublicDir(t), Proxies: proxies, Routes: func(rt *routing.Router) {
			rt.Get("/ui/login/form", func(*web.Request) *web.Response {
				return inertia.Render("login/form", inertia.Props{})
			})
			rt.Post("/ui/login/form", func(*web.Request) *web.Response {
				return web.Invalid("handle", "Enter your handle.")
			})
		}},
	)
	get := httptest.NewRequest(
		http.MethodGet,
		"http://pear.example/ui/login/form?request=k",
		http.NoBody,
	)
	get.Header.Set("X-Forwarded-Proto", "https")
	getRes := serve(u, get)
	defer func() { _ = getRes.Body.Close() }()
	c := cookieNamed(getRes, "pear_session")
	require.NotNil(t, c)

	post := httptest.NewRequest(
		http.MethodPost,
		"http://pear.example/ui/login/form",
		strings.NewReader(`{"handle":""}`),
	)
	post.Header.Set("Content-Type", "application/json")
	post.Header.Set("X-Inertia", "true")
	post.Header.Set("X-Requested-With", "XMLHttpRequest")
	post.Header.Set("Accept", "text/html, application/xhtml+xml")
	post.Header.Set("Sec-Fetch-Site", "same-origin")
	post.Header.Set("X-Forwarded-Proto", "https")
	post.Header.Set("Referer", "https://pear.example/ui/login/form?request=k")
	post.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	res := serve(u, post)
	defer func() { _ = res.Body.Close() }()

	require.Equal(t, http.StatusFound, res.StatusCode)
	loc := res.Header.Get("Location")
	require.NotEmpty(t, loc)
	require.False(t, strings.HasPrefix(loc, "http://"), "redirect %q left https", loc)
}

func TestNewRequiresSessions(t *testing.T) {
	_, err := New(Options{PublicDir: builtPublicDir(t), Routes: testRoutes})

	require.Error(t, err)
}
