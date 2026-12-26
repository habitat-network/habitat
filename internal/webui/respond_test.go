package webui

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"go.laravel.com/inertia"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

func TestSeeOtherRedirectsWith303(t *testing.T) {
	u := newTestUI(t, Options{PublicDir: builtPublicDir(t), Routes: func(rt *routing.Router) {
		rt.Get("/ui/from", func(*web.Request) *web.Response { return SeeOther("/ui/to?x=1") })
	}})

	res := webtest.New(t, u).WithoutRedirects().Get(base + "/ui/from")

	require.Equal(t, http.StatusSeeOther, res.Status)
	require.Equal(t, "/ui/to?x=1", res.Header.Get("Location"))
}

func TestFormErrorGoesToTheNamedPage(t *testing.T) {
	const page = "/ui/form?return=%2Fmine"
	u := newTestUI(t, Options{PublicDir: builtPublicDir(t), Routes: func(rt *routing.Router) {
		rt.Get("/ui/form", func(*web.Request) *web.Response {
			return inertia.Render("form", inertia.Props{})
		})
		rt.Post("/ui/form", func(*web.Request) *web.Response {
			return FormError(page, "handle", "Enter your handle.")
		})
	}})
	client := webtest.New(t, u).WithHeader("Sec-Fetch-Site", "same-origin").WithoutRedirects()

	// The Referer is another tab's page.
	res := client.From(base+"/ui/form?return=%2Fother").Post(base+"/ui/form", nil)

	require.Equal(t, page, res.Header.Get("Location"))
	client.Get(base+page).AssertProp("errors", map[string]string{"handle": "Enter your handle."})
}
