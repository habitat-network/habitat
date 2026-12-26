package authorize

import (
	"net/http"

	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/oauthserver"
)

// respond shows the browser the answer to its request.
func respond(a oauthserver.Answer) *web.Response {
	if a.Location == "" {
		return noStore(web.JSON(a.Error).WithStatus(a.Error.CodeField))
	}
	return noStore(leave(a.Location))
}

func noStore(res *web.Response) *web.Response {
	return res.WithHeader("Cache-Control", "no-store").WithHeader("Pragma", "no-cache")
}

// leave sends the browser on to loc, another site. It is inertia.Location,
// which keeps an XHR of Inertia's from following the redirect across origins
// itself, but answers any other request with a 303 as fosite does. Every answer
// to a client passes here, so this is the last check of where it goes.
func leave(loc string) *web.Response {
	if oauthserver.IsRefusedRedirect(loc) {
		return web.Abortf(http.StatusBadRequest, msgClientInvalid)
	}
	return inertia.Location(loc).Then(func(_ *web.Request, res *web.Response) error {
		if res.Status == http.StatusFound {
			res.Status = http.StatusSeeOther
		}
		return nil
	})
}
