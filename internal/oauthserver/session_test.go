package oauthserver

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"

	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/webui"
)

const testSessionBase = "https://pear.test"

// browserIDRecorder serves routes that note the browser ID each request saw,
// without putting it in the response.
type browserIDRecorder struct {
	ui  *webui.UI
	ids []BrowserID
}

func newBrowserIDRecorder(t *testing.T) *browserIDRecorder {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ui", ".vite"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "ui", ".vite", "manifest.json"), []byte(testUIManifest), 0o644,
	))
	rec := &browserIDRecorder{}
	// route records the browser ID and then does to the session what after does.
	route := func(after func(r *web.Request)) func(*web.Request) *web.Response {
		return func(r *web.Request) *web.Response {
			id, err := browserOf(r)
			if err != nil {
				return web.Fail(fmt.Errorf("browser id: %w", err))
			}
			rec.ids = append(rec.ids, id)
			after(r)
			return web.Text("ok")
		}
	}
	ui, err := webui.New(webui.Options{
		Sessions:  webui.KeyvalSessions(keyval_testutil.New(t), 30*time.Minute),
		PublicDir: dir,
		Routes: func(rt *routing.Router) {
			rt.Get("/ui/id", route(func(*web.Request) {}))
			rt.Get("/ui/regenerate", route(func(r *web.Request) { r.Session().Regenerate() }))
			rt.Get("/ui/invalidate", route(func(r *web.Request) { r.Session().Invalidate() }))
		},
	})
	require.NoError(t, err)
	rec.ui = ui
	return rec
}

// A flow started before the session ID changes still belongs to the browser.
func TestBrowserIDSurvivesRegenerate(t *testing.T) {
	rec := newBrowserIDRecorder(t)
	client := webtest.New(t, rec.ui)

	before := client.Get(testSessionBase + "/ui/id").AssertOK().Cookie("pear_session")
	after := client.Get(testSessionBase + "/ui/regenerate").AssertOK().Cookie("pear_session")
	client.Get(testSessionBase + "/ui/id").AssertOK()

	require.NotNil(t, before)
	require.NotNil(t, after)
	require.NotEqual(t, before.Value, after.Value)
	require.Len(t, rec.ids, 3)
	require.NotEmpty(t, rec.ids[0])
	require.Equal(t, rec.ids[0], rec.ids[1])
	require.Equal(t, rec.ids[0], rec.ids[2])
}

func TestBrowserIDDiffersPerBrowser(t *testing.T) {
	rec := newBrowserIDRecorder(t)

	webtest.New(t, rec.ui).Get(testSessionBase + "/ui/id").AssertOK()
	webtest.New(t, rec.ui).Get(testSessionBase + "/ui/id").AssertOK()

	require.Len(t, rec.ids, 2)
	require.NotEqual(t, rec.ids[0], rec.ids[1])
}

func TestBrowserIDGoneAfterInvalidate(t *testing.T) {
	rec := newBrowserIDRecorder(t)
	client := webtest.New(t, rec.ui)

	client.Get(testSessionBase + "/ui/invalidate").AssertOK()
	client.Get(testSessionBase + "/ui/id").AssertOK()

	require.Len(t, rec.ids, 2)
	require.NotEmpty(t, rec.ids[1])
	require.NotEqual(t, rec.ids[0], rec.ids[1])
}

func TestBrowserIDNotInResponse(t *testing.T) {
	rec := newBrowserIDRecorder(t)
	client := webtest.New(t, rec.ui)

	first := client.Get(testSessionBase + "/ui/id").AssertStatus(http.StatusOK)
	second := client.Get(testSessionBase + "/ui/id").AssertStatus(http.StatusOK)

	require.Len(t, rec.ids, 2)
	id := string(rec.ids[0])
	require.NotEmpty(t, id)
	for _, res := range []*webtest.Response{first, second} {
		require.NotContains(t, res.Body, id)
		require.NotContains(t, fmt.Sprint(res.Header), id)
	}
}
