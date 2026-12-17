package oauthserver

import (
	"context"
	"net/http"
	"net/url"

	"github.com/ory/fosite"
	"go.laravel.com/inertia"
	"go.laravel.com/web"
)

// The authorize responses below copy fosite's WriteAuthorizeResponse and
// WriteAuthorizeError (v0.49.0, authorize_write.go and authorize_error.go),
// which write to an http.ResponseWriter, so the browser routes can return them
// as a *web.Response. They cover only the default, query and fragment response
// modes: pear's clients list no others (see GetResponseModes), so fosite
// rejects form_post before a response is written, and pear configures no
// response-mode extension. TestAuthorizeResponsesMatchFosite catches drift
// when fosite is upgraded.

// authorizeRedirect returns the redirect that sends the browser back to the
// client with resp, and the URL it goes to.
func authorizeRedirect(ar fosite.AuthorizeRequester, resp fosite.AuthorizeResponder) (string, *web.Response) {
	// fosite changes the request's own URL in place; a copy leaves it alone.
	redir := *ar.GetRedirectURI()
	params := resp.GetParameters()
	var loc string
	if ar.GetResponseMode() == fosite.ResponseModeFragment {
		// The endpoint URI MUST NOT include a fragment component.
		redir.Fragment = ""
		loc = redir.String()
		if len(params) > 0 {
			loc += "#" + params.Encode()
		}
	} else {
		// Built here rather than with web.Response.WithQuery, which appends
		// and so would repeat a key the client's redirect URI already has.
		q := redir.Query()
		for k := range params {
			q.Set(k, params.Get(k))
		}
		redir.RawQuery = q.Encode()
		loc = redir.String()
	}
	res := web.Redirect(loc).WithStatus(http.StatusSeeOther)
	for k := range resp.GetHeader() {
		res.WithHeader(k, resp.GetHeader().Get(k))
	}
	return loc, noStore(res)
}

// authorizeError returns fosite's answer to a failed authorize request: a
// redirect back to the client with the error, and the URL it goes to, or,
// when the client's redirect URI can't be trusted, the error as JSON and an
// empty URL.
func (o *OAuthServer) authorizeError(
	ctx context.Context, ar fosite.AuthorizeRequester, err error,
) (string, *web.Response) {
	rfc := fosite.ErrorToRFC6749Error(err).
		WithLegacyFormat(o.config.GetUseLegacyErrorFormat(ctx)).
		WithExposeDebug(o.config.GetSendDebugMessagesToClients(ctx))
	if ar == nil || !ar.IsRedirectURIValid() {
		return "", noStore(web.JSON(rfc).WithStatus(rfc.CodeField))
	}

	redir := *ar.GetRedirectURI()
	// The endpoint URI MUST NOT include a fragment component.
	redir.Fragment = ""
	v := rfc.ToValues()
	v.Set("state", ar.GetState())
	var loc string
	if ar.GetResponseMode() == fosite.ResponseModeFragment {
		loc = redir.String() + "#" + v.Encode()
	} else {
		// fosite keeps both the error's values and the URI's own, even for a
		// key they share.
		for key, values := range redir.Query() {
			for _, value := range values {
				v.Add(key, value)
			}
		}
		redir.RawQuery = v.Encode()
		loc = redir.String()
	}
	return loc, noStore(web.Redirect(loc).WithStatus(http.StatusSeeOther))
}

func noStore(res *web.Response) *web.Response {
	return res.WithHeader("Cache-Control", "no-store").WithHeader("Pragma", "no-cache")
}

// leave sends the browser on to loc. A request from Inertia's client gets
// inertia.Location, since the XHR would otherwise follow the redirect across
// origins itself; any other request gets res.
func leave(r *web.Request, loc string, res *web.Response) *web.Response {
	if r.Header.Get("X-Inertia") != "" && loc != "" {
		return inertia.Location(loc)
	}
	return res
}

// pagePath is the URL of the sign-in page at path for the request requestKey
// names, such as /ui/login/consent?request=<key>.
func pagePath(path, requestKey string) string {
	return path + "?" + url.Values{"request": {requestKey}}.Encode()
}
