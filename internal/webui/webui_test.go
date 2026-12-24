package webui

import (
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
	"go.laravel.com/webtest"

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

const base = "https://pear.test"

func TestKernelRendersRootViewWithPageJSON(t *testing.T) {
	webtest.New(t, newBuiltUI(t)).Get(base+"/ui/login/test").
		AssertOK().
		AssertHeaderContains("Content-Type", "text/html").
		AssertSee(`<script data-page="app" type="application/json">`).
		AssertInertia("login/test").
		AssertProp("x", 1)
}

func TestKernelInertiaVisitReturnsJSON(t *testing.T) {
	webtest.New(t, newBuiltUI(t)).Get(base+"/ui/login/test").
		Reload().
		AssertOK().
		AssertHeaderContains("Content-Type", "application/json").
		AssertHeader("X-Inertia", "true").
		AssertInertia("login/test").
		AssertProp("x", 1)
}

func TestKernelVersionMismatchForcesReload(t *testing.T) {
	webtest.New(t, newBuiltUI(t)).
		WithHeader("X-Inertia", "true").
		WithHeader("X-Inertia-Version", "stale").
		Get(base + "/ui/login/test").
		AssertConflict().
		AssertHeaderPresent("X-Inertia-Location")
}

func TestKernelSessionCookieIsServerSide(t *testing.T) {
	client := webtest.New(t, newBuiltUI(t))

	res := client.Get(base + "/ui/login/test").AssertOK()
	sess := res.Cookie("pear_session")
	require.NotNil(t, sess)
	require.Len(t, sess.Value, 40)
	require.True(t, sess.HttpOnly)
	require.True(t, sess.Secure)
	require.Equal(t, http.SameSiteLaxMode, sess.SameSite)
	require.Equal(t, 1800, sess.MaxAge)

	// The client sends the cookie back, and the value stays on the server.
	client.Post(base+"/ui/login/test", nil).AssertOK().AssertSee("seen")
}

func TestKernelRejectsCrossSitePost(t *testing.T) {
	webtest.New(t, newBuiltUI(t)).
		WithHeader("Sec-Fetch-Site", "cross-site").
		Post(base+"/ui/login/test", nil).
		AssertForbidden()
}

func TestKernelGarbageSessionCookieStartsFresh(t *testing.T) {
	for _, c := range []*http.Cookie{
		{Name: "pear_session", Value: "not-a-real-id"},
		// The gorilla/sessions cookie pear set before it moved to Laravel
		// sessions may still be in browsers.
		{Name: "auth-session", Value: "MTcwMDAwMDAwMHxEdi1CQkFFQ180SUFBUkFCRUFBQV98"},
	} {
		t.Run(c.Name, func(t *testing.T) {
			webtest.New(t, newBuiltUI(t)).
				WithCookie(c.Name, c.Value).
				Get(base + "/ui/login/test").
				AssertOK()
		})
	}
}

func TestKernelAbortRendersErrorPage(t *testing.T) {
	webtest.New(t, newBuiltUI(t)).Get(base+"/ui/login/fail").
		AssertBadRequest().
		AssertHeaderContains("Content-Type", "text/html").
		AssertInertia("Error").
		AssertProp("error.message", "This sign-in request expired.")
}

func TestKernelServerErrorHidesMessage(t *testing.T) {
	u := newTestUI(t, Options{PublicDir: builtPublicDir(t), Routes: func(rt *routing.Router) {
		rt.Get("/ui/login/boom", func(*web.Request) *web.Response {
			return web.Abortf(http.StatusInternalServerError, "database password is hunter2")
		})
	}})

	webtest.New(t, u).Get(base+"/ui/login/boom").
		AssertInternalServerError().
		AssertInertia("Error").
		AssertProp("error.message", "Server Error").
		AssertDontSee("hunter2")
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

	res := webtest.New(t, u).Get(base + "/ui/assets/x.js").AssertOK()
	require.Equal(t, "console.log(1)", res.Body)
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
			webtest.New(t, u).WithoutRedirects().Get(base + path).AssertNotFound()
		})
	}
}

func TestRootViewWritesManifestTags(t *testing.T) {
	webtest.New(t, newBuiltUI(t)).Get(base + "/ui/login/test").
		AssertSee(`<script type="module" src="/ui/assets/main.js">`)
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

	res := webtest.New(t, u).Get(base + "/ui/login/test").
		AssertOK().
		AssertSee("/ui/@react-refresh").
		AssertSee("/ui/@vite/client").
		AssertSee("/ui/src/main.tsx").
		AssertInertia("login/test")

	// A dev-mode page reloads with the "dev" version, and a visit carrying it
	// isn't sent back as a version mismatch.
	res.Reload().AssertOK().AssertInertia("login/test")
	webtest.New(t, u).
		WithHeader("X-Inertia", "true").
		WithHeader("X-Inertia-Version", "dev").
		Get(base + "/ui/login/test").
		AssertOK()
}

func TestDevModeProxiesUnroutedPaths(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/ui/src/main.tsx", r.URL.Path)
		_, _ = w.Write([]byte("from dev server"))
	}))
	defer upstream.Close()
	u := newTestUI(t, Options{DevServer: upstream.URL})

	res := webtest.New(t, u).Get(base + "/ui/src/main.tsx").AssertOK()
	require.Equal(t, "from dev server", res.Body)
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
	client := webtest.New(t, u).
		WithHeader("X-Forwarded-Proto", "https").
		WithoutRedirects()
	client.Get("http://pear.example/ui/login/form?request=k").
		AssertOK().
		AssertCookiePresent("pear_session")

	res := client.
		WithHeader("X-Inertia", "true").
		WithHeader("X-Requested-With", "XMLHttpRequest").
		WithHeader("Accept", "text/html, application/xhtml+xml").
		From("https://pear.example/ui/login/form?request=k").
		PostBody("http://pear.example/ui/login/form", "application/json", []byte(`{"handle":""}`)).
		AssertFound().
		AssertInvalidMessage("handle", "Enter your handle.")
	loc := res.Header.Get("Location")
	require.NotEmpty(t, loc)
	require.False(t, strings.HasPrefix(loc, "http://"), "redirect %q left https", loc)
}

func TestNewRequiresSessions(t *testing.T) {
	_, err := New(Options{PublicDir: builtPublicDir(t), Routes: testRoutes})

	require.Error(t, err)
}

func TestKernelPagesRefuseFramingAndReferrers(t *testing.T) {
	client := webtest.New(t, newBuiltUI(t))
	for _, res := range []*webtest.Response{
		client.Get(base + "/ui/login/test").AssertOK(),
		client.Get(base + "/ui/login/fail").AssertBadRequest(),
		client.WithHeader("Sec-Fetch-Site", "cross-site").
			Post(base+"/ui/login/test", nil).AssertForbidden(),
	} {
		res.AssertHeader("Content-Security-Policy", "frame-ancestors 'none'").
			AssertHeader("Referrer-Policy", "no-referrer")
	}
}
