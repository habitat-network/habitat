package webui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		opts.Sessions = KeyvalSessions(keyval_testutil.New(t))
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
	sess := res.Cookie(SessionCookie)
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

// A browser leaves the session cookie out of another site's POST. Answering
// with a new session would replace the visitor's own, signing them out.
func TestKernelCrossSitePostKeepsSession(t *testing.T) {
	for _, site := range []string{"cross-site", ""} {
		res := webtest.New(t, newBuiltUI(t)).
			WithHeader("Sec-Fetch-Site", site).
			Post(base+"/ui/login/test", nil).
			AssertForbidden().
			AssertHeader("X-Csrf-Error", "token-mismatch")
		require.Empty(t, res.Header.Values("Set-Cookie"))
	}
}

// Pear's own form still submits after its session has expired.
func TestKernelSameOriginPostWithoutSessionStartsOne(t *testing.T) {
	res := webtest.New(t, newBuiltUI(t)).
		WithHeader("Sec-Fetch-Site", "same-origin").
		Post(base+"/ui/login/test", nil).
		AssertOK()
	require.NotNil(t, res.Cookie(SessionCookie))
}

func TestKernelGarbageSessionCookieStartsFresh(t *testing.T) {
	for _, c := range []*http.Cookie{
		{Name: SessionCookie, Value: "not-a-real-id"},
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
		Sessions:  KeyvalSessions(keyval_testutil.New(t)),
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
		Sessions:  KeyvalSessions(keyval_testutil.New(t)),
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
		AssertCookiePresent(SessionCookie)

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

// A form sent back with an error isn't kept: it may hold secrets.
func TestKernelDoesNotStoreRefusedInput(t *testing.T) {
	sessions := keyval_testutil.New(t)
	u := newTestUI(t, Options{
		PublicDir: builtPublicDir(t),
		Sessions:  KeyvalSessions(sessions),
		Routes: func(rt *routing.Router) {
			rt.Post("/ui/login/form", func(*web.Request) *web.Response {
				return web.Invalid("key", "That key didn't work.")
			})
			rt.Get("/ui/login/form", func(r *web.Request) *web.Response {
				old, _ := r.Session().Value[map[string]any]("_old_input")
				return web.JSON(old)
			})
		},
	})
	client := webtest.New(t, u).WithHeader("Sec-Fetch-Site", "same-origin")
	client.PostBody(
		base+"/ui/login/form",
		"application/json",
		[]byte(`{"key":"s3cret","more":{"token":"s3cret"}}`),
	).AssertInvalidMessage("key", "That key didn't work.")

	res := client.Get(base + "/ui/login/form").AssertOK()

	require.NotContains(t, res.Body, "s3cret")
}

func TestNewRequiresSessions(t *testing.T) {
	_, err := New(Options{PublicDir: builtPublicDir(t), Routes: testRoutes})

	require.Error(t, err)
}

// Every response the Kernel writes for a routed path must refuse framing and
// send no referrer to other sites, including those it builds outside the
// route's middleware. Pear's own forms need theirs: a validation error
// redirects back to it.
func TestEveryPageSendsSecurityHeaders(t *testing.T) {
	u := newTestUI(t, Options{PublicDir: builtPublicDir(t), Routes: func(rt *routing.Router) {
		testRoutes(rt)
		rt.Get("/ui/login/redirect", func(*web.Request) *web.Response {
			return web.Redirect("/ui/login/test").WithStatus(http.StatusSeeOther)
		})
	}})

	for _, c := range []struct {
		name   string
		method string
		path   string
		status int
	}{
		{"page", http.MethodGet, "/ui/login/test", http.StatusOK},
		{"redirect", http.MethodGet, "/ui/login/redirect", http.StatusSeeOther},
		{"abort", http.MethodGet, "/ui/login/fail", http.StatusBadRequest},
		{"csrf mismatch", http.MethodPost, "/ui/login/test", http.StatusForbidden},
		{"method not allowed", http.MethodPut, "/ui/login/test", http.StatusMethodNotAllowed},
		{"options", http.MethodOptions, "/ui/login/test", http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, base+c.path, http.NoBody)
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			res := httptest.NewRecorder()

			u.ServeHTTP(res, req)

			require.Equal(t, c.status, res.Code)
			require.Equal(t, "frame-ancestors 'none'", res.Header().Get("Content-Security-Policy"))
			require.Equal(t, "same-origin", res.Header().Get("Referrer-Policy"))
		})
	}
}

// Browsers accept a __Host- cookie only if it is Secure, has Path=/ and names
// no Domain, so a sibling subdomain can't plant one.
func TestSessionCookieIsHostPrefixed(t *testing.T) {
	sess := webtest.New(t, newBuiltUI(t)).Get(base + "/ui/login/test").
		AssertOK().
		Cookie("__Host-pear_session")

	require.NotNil(t, sess)
	require.Equal(t, "/", sess.Path)
	require.True(t, sess.Secure)
	require.True(t, sess.HttpOnly)
	require.Empty(t, sess.Domain)
}
