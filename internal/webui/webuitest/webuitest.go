// Package webuitest serves routes in tests as pear serves its browser routes.
package webuitest

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.laravel.com/routing"
	"go.laravel.com/vite"

	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/webui"
)

const manifest = `{"src/main.tsx":{"file":"assets/main.js"}}`

// Handler serves browser routes through a webui Kernel, as pear mounts them.
type Handler struct {
	ui      *webui.UI
	version string
}

// New returns routes served by a webui Kernel with its sessions in sessions
// and a production build's manifest.
func New(t *testing.T, sessions keyval.Store, routes func(*routing.Router)) *Handler {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ui", ".vite"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "ui", ".vite", "manifest.json"), []byte(manifest), 0o644,
	))
	ui, err := webui.New(webui.Options{
		Sessions:  webui.KeyvalSessions(sessions),
		Routes:    routes,
		PublicDir: dir,
	})
	require.NoError(t, err)
	version, err := (&vite.Vite{PublicDir: dir, BuildDir: "ui"}).ManifestHash()
	require.NoError(t, err)
	return &Handler{ui: ui, version: version}
}

// Paths are the paths to mount the handler at.
func (h *Handler) Paths() []string { return h.ui.Paths() }

// ServeHTTP adds what a browser and Inertia's client send that Go's HTTP
// client doesn't: Sec-Fetch-Site on same-origin requests, which the CSRF
// check reads, and the asset version on Inertia visits.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Sec-Fetch-Site") == "" {
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if r.Header.Get("X-Inertia") != "" && r.Header.Get("X-Inertia-Version") == "" {
		r.Header.Set("X-Inertia-Version", h.version)
	}
	h.ui.ServeHTTP(w, r)
}
