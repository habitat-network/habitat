package oauthserver

import (
	"context"
	"net/http"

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
// client with resp.
func authorizeRedirect(
	ar fosite.AuthorizeRequester,
	resp fosite.AuthorizeResponder,
) *web.Response {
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
	res := leave(loc)
	for k := range resp.GetHeader() {
		res.WithHeader(k, resp.GetHeader().Get(k))
	}
	return noStore(res)
}

// authorizeError is errorResponse for a request that failed. It logs err, whose
// debug text the client isn't sent, so callers don't.
func (o *OAuthServer) authorizeError(
	ctx context.Context, ar fosite.AuthorizeRequester, err error,
) *web.Response {
	logError(ctx, err)
	return o.errorResponse(ctx, ar, err)
}

// errorResponse returns fosite's answer to an authorize request that ends in
// err: a redirect back to the client with the error, or, when the client's
// redirect URI can't be trusted, the error as JSON.
func (o *OAuthServer) errorResponse(
	ctx context.Context, ar fosite.AuthorizeRequester, err error,
) *web.Response {
	rfc := fosite.ErrorToRFC6749Error(err).
		WithLegacyFormat(o.config.GetUseLegacyErrorFormat(ctx)).
		WithExposeDebug(o.config.GetSendDebugMessagesToClients(ctx))
	if ar == nil || !ar.IsRedirectURIValid() {
		return noStore(web.JSON(rfc).WithStatus(rfc.CodeField))
	}

	redir := *ar.GetRedirectURI()
	// The endpoint URI MUST NOT include a fragment component.
	redir.Fragment = ""
	v := rfc.ToValues()
	v.Set("state", ar.GetState())
	v.Set("iss", o.issuerFor(ar.GetClient())) // RFC 9207, which fosite leaves out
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
	return noStore(leave(loc))
}

func noStore(res *web.Response) *web.Response {
	return res.WithHeader("Cache-Control", "no-store").WithHeader("Pragma", "no-cache")
}

// leave sends the browser on to loc, another site. It is inertia.Location,
// which keeps an XHR of Inertia's from following the redirect across origins
// itself, but answers any other request with a 303 as fosite does. Every answer
// to a client passes here, so this is the last check of where it goes.
func leave(loc string) *web.Response {
	if isRefusedRedirect(loc) {
		return web.Abortf(http.StatusBadRequest, msgClientInvalid)
	}
	return inertia.Location(loc).Then(func(_ *web.Request, res *web.Response) error {
		if res.Status == http.StatusFound {
			res.Status = http.StatusSeeOther
		}
		return nil
	})
}
