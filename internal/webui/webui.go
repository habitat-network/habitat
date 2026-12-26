// Package webui serves the pear-pages UI (the browser sign-in pages and the
// browser half of pear's OAuth flows) from a standalone Laravel for Go
// web.Kernel, with Inertia page props and server-side sessions.
//
// It builds only the Kernel, not a full laravel.New app, so it supplies what
// the app scope would: the root view, the session store, and the Vite asset
// tags and version. Handlers are registered through Options.Routes.
//
// Every response on a routed path forbids framing and sends no referrer to
// other sites.
//
// Sessions are server-side: the browser holds only the __Host-pear_session
// cookie (30 minutes idle) and the payload lives in the keyval namespace
// ui_sessions (see KeyvalSessions). Flow state is not kept in the session, so
// that concurrent sign-ins in one browser don't overwrite each other. Its
// records last 10 minutes: the signin package keeps them in the keyval
// namespace signin, the authorize package in interactions, and the
// connections package in oauth_flows.
//
// The production build is produced by the pear-pages app into
// PublicDir/ui and served from disk; it is not embedded in the binary. During
// development, assets the Kernel doesn't route are reverse-proxied to the
// pear-pages dev server instead (see New) so UI changes are reflected without
// rebuilding. In that mode a Vite hot file containing "/ui" is written, so the
// Vite client loads from /ui/@vite/client through pear's proxy.
package webui

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/inertia"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/session"
	"go.laravel.com/web"
)

// SessionCookie names the session cookie. The __Host- prefix makes browsers
// accept it only when Secure, with Path=/ and no Domain, so a sibling subdomain
// can't plant one.
const SessionCookie = "__Host-pear_session"

// sessionLifetime is how long an idle sign-in session lasts.
const sessionLifetime = 30 * time.Minute

// Options configures New.
type Options struct {
	// DevServer is the pear-pages dev server's URL. When set, unrouted /ui/
	// paths are reverse-proxied to it and PublicDir is ignored.
	DevServer string
	// PublicDir holds the production build at PublicDir/ui, including Vite's
	// manifest at PublicDir/ui/.vite/manifest.json.
	PublicDir string
	// Sessions stores session payloads; see KeyvalSessions.
	Sessions session.Store
	// Routes registers the Kernel's handlers. Every route it registers runs
	// with sessions, CSRF protection and Inertia. None can take another
	// site's POST: see refuseForeignPosts.
	Routes func(rt *routing.Router)
	// Proxies lists the reverse proxies trusted for X-Forwarded-* headers.
	// Behind a TLS-terminating proxy the Kernel otherwise sees plain HTTP, so
	// the redirects it builds (such as web.Invalid's back to the form) would
	// point at http:// and the https page's Inertia request would be blocked
	// as mixed content.
	Proxies web.Proxies
}

// UI serves the Kernel's routes and the pear-pages assets.
type UI struct {
	kernel *web.Kernel
	assets http.Handler
	paths  []string
	routed map[string]bool
}

// New builds the Kernel and the asset handler. It fails if opts.Sessions is
// nil or the production build's manifest can't be read, so a missing build
// surfaces at startup rather than on the first page load.
func New(opts Options) (*UI, error) {
	// A nil Store makes middleware.StartSession fall back to cookie sessions,
	// which this Kernel doesn't configure, so every request would fail. Refuse
	// at startup instead.
	if opts.Sessions == nil {
		return nil, errors.New("ui sessions store is required")
	}
	v, version, err := newVite(opts.PublicDir, opts.DevServer)
	if err != nil {
		return nil, err
	}

	var assets http.Handler
	if opts.DevServer != "" {
		target, err := url.Parse(opts.DevServer)
		if err != nil {
			return nil, fmt.Errorf("parsing ui dev server %q: %w", opts.DevServer, err)
		}
		assets = httputil.NewSingleHostReverseProxy(target)
	} else {
		assets = http.FileServer(noDirs{http.Dir(opts.PublicDir)})
	}

	rt := routing.New()
	group := rt.Middleware(
		refuseForeignPosts{},
		middleware.StartSession{Store: opts.Sessions},
		middleware.ValidateCSRFToken{},
		inertia.Middleware{
			// Set explicitly: the default calls vite.From, which panics
			// without the full-app scope.
			Version:   func(*web.Request) string { return version },
			ErrorPage: "Error",
		},
		assetTags{vite: v},
		errorMessages{},
	)
	if opts.Routes != nil {
		opts.Routes(group)
	}
	h, err := rt.Handler()
	if err != nil {
		return nil, fmt.Errorf("building ui routes: %w", err)
	}

	u := &UI{
		kernel: &web.Kernel{
			Config:  kernelConfig(),
			Handler: h,
			Views:   newRootView(),
			Proxies: opts.Proxies,
			// A refused form is not kept in the session: no page reads it back,
			// and it may hold secrets.
			Errors: web.Errors{DontFlash: []string{"*"}},
		},
		assets: assets,
		routed: map[string]bool{},
	}
	// A URI registered for several methods is one path to mount.
	for _, route := range rt.Routes() {
		if !u.routed[route.URI] {
			u.routed[route.URI] = true
			u.paths = append(u.paths, route.URI)
		}
	}
	return u, nil
}

func kernelConfig() *config.Config {
	cfg := config.Default()
	// The default title and cookie names derive from "Laravel".
	cfg.App.Name = "Habitat"
	cfg.Session.Cookie = SessionCookie
	cfg.Session.Path = "/"
	cfg.Session.Lifetime = sessionLifetime
	cfg.Session.Secure = config.SecureAlways
	cfg.Session.HTTPOnly = true
	// Lax, not Strict: the PDS and Google callbacks are top-level GET
	// navigations from another site and must carry the session.
	cfg.Session.SameSite = http.SameSiteLaxMode
	return cfg
}

// refuseForeignPosts refuses a POST that carries no session cookie and that the
// browser doesn't say is from pear's own page, as another site's is: SameSite=Lax
// keeps the cookie out of it. ValidateCSRFToken would refuse it as well, but only
// after StartSession had answered with a new session, whose cookie would replace
// the visitor's own and sign them out. It must run outside StartSession.
type refuseForeignPosts struct{}

func (refuseForeignPosts) Handle(r *web.Request, next web.Next) *web.Response {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return next(r)
	}
	if _, err := r.Cookie(SessionCookie); err == nil ||
		r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return next(r)
	}
	return web.Fail(middleware.ErrCSRFTokenMismatch)
}

// ServeHTTP sends the Kernel's routes to the Kernel and every other path to
// the built assets (or the dev server).
//
// The security headers are set here rather than in a route middleware because
// the Kernel answers some requests for a routed path, such as a 405 or an
// OPTIONS, without running any.
func (u *UI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if u.routed[r.URL.Path] {
		// frame-ancestors stops another site overlaying a page to steal
		// clicks. same-origin keeps a page's URL from the sites it links to,
		// while pear's own forms still send the Referer that a validation
		// error redirects back to.
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "same-origin")
		u.kernel.ServeHTTP(w, r)
		return
	}
	u.assets.ServeHTTP(w, r)
}

// Paths returns the URI of every route Options.Routes registered, for the
// caller to mount on its own router alongside the /ui/ asset prefix.
func (u *UI) Paths() []string {
	return u.paths
}

// noDirs is an http.FileSystem that hides directories, so the file server
// answers 404 for them instead of listing the build's contents.
type noDirs struct {
	fs http.FileSystem
}

func (d noDirs) Open(name string) (http.File, error) {
	f, err := d.fs.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		_ = f.Close()
		return nil, fs.ErrNotExist
	}
	return f, nil
}

// errorMessages renders a 4xx web.Error that carries a message as the Error
// page with that message, such as "This sign-in request expired.".
// inertia.Middleware's ErrorPage builds its message with reason.Page, which
// keeps the handler's message only on a 403 and shows the status phrase
// ("Bad Request") otherwise, so a person couldn't tell why sign-in failed.
// 5xx errors, whose messages may leak internals, and requests that expect
// JSON are left to ErrorPage and Laravel's own handling. It must run inside
// inertia.Middleware, which inertia.Render needs.
type errorMessages struct{}

func (errorMessages) Handle(r *web.Request, next web.Next) *web.Response {
	res := next(r)
	if res.Status < 400 || res.Status >= 500 || r.ExpectsJSON() {
		return res
	}
	var e *web.Error
	if !errors.As(res.Cause(), &e) || e.Message == "" {
		return res
	}
	return inertia.Render("Error", inertia.Props{
		"error": map[string]any{"status": res.Status, "message": e.Message},
	}).WithStatus(res.Status)
}
