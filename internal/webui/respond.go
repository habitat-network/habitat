package webui

import (
	"net/http"

	"go.laravel.com/web"
)

// SeeOther redirects within pear's own sign-in pages and to login providers,
// with the status pear has always used for them.
func SeeOther(loc string) *web.Response {
	return web.Redirect(loc).WithStatus(http.StatusSeeOther)
}

// FormError sends the person back to the form at page with message on field.
// web.Invalid would go to the Referer, which a browser may strip, or else to
// the last page loaded, which may be another tab's.
func FormError(page, field, message string) *web.Response {
	return web.Redirect(page).WithError(field, message)
}
