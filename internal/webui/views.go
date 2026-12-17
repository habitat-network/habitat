package webui

import (
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"go.laravel.com/inertia"
	"go.laravel.com/vite"
	"go.laravel.com/web"
)

//go:embed app.html
var appHTML string

// rootTemplate is the name inertia.Middleware renders on full page visits
// when its RootView is empty.
const rootTemplate = "app"

// rootView implements web.Views over html/template. Laravel's view package
// needs the full-app scope, which a standalone Kernel doesn't have, and the
// pages only need the one root template.
type rootView struct {
	t *template.Template
}

func newRootView() rootView {
	return rootView{t: template.Must(template.New(rootTemplate).Parse(appHTML))}
}

func (v rootView) Has(name string) bool { return v.t.Lookup(name) != nil }

func (v rootView) Render(_ context.Context, w io.Writer, name string, data any, _ ...string) error {
	return v.t.ExecuteTemplate(w, name, data)
}

// entry is the pear-pages entry point, as Vite's manifest and dev server name
// it.
const entry = "src/main.tsx"

// devVersion is the Inertia asset version in development, where the dev
// server hot-reloads assets and there is no manifest to hash.
const devVersion = "dev"

// newVite returns the *vite.Vite that writes the root view's script tags, and
// the Inertia asset version. vite.From would panic without the full-app
// scope, so pear builds its own.
//
// In development it points Vite's hot file at "/ui" rather than at the dev
// server's own URL, so the tags load same-origin /ui/ paths that pear's
// reverse proxy forwards to the dev server.
func newVite(publicDir, devServer string) (*vite.Vite, string, error) {
	v := &vite.Vite{PublicDir: publicDir, BuildDir: "ui", Cache: true}
	if devServer != "" {
		dir, err := os.MkdirTemp("", "pear-ui-hot")
		if err != nil {
			return nil, "", fmt.Errorf("creating ui hot file dir: %w", err)
		}
		v.HotFile = filepath.Join(dir, "hot")
		if err := os.WriteFile(v.HotFile, []byte("/ui"), 0o600); err != nil {
			return nil, "", fmt.Errorf("writing ui hot file: %w", err)
		}
		return v, devVersion, nil
	}

	version, err := v.ManifestHash()
	if err != nil {
		return nil, "", fmt.Errorf("reading ui build manifest: %w", err)
	}
	return v, version, nil
}

// assetTags is route middleware that hands the root view its script tags. It
// must run inside inertia.Middleware, whose request state ViewData writes to.
type assetTags struct {
	vite *vite.Vite
}

func (m assetTags) Handle(r *web.Request, next web.Next) *web.Response {
	tags, err := m.vite.Tags(r.Context(), entry)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "writing ui asset tags: %w", err)
	}
	inertia.ViewData(r, "assets", m.vite.ReactRefresh(r.Context())+"\n"+tags)
	return next(r)
}
