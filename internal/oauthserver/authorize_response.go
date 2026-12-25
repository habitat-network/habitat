package oauthserver

import (
	"context"
	"net/http"

	"github.com/ory/fosite"
	"go.laravel.com/inertia"
	"go.laravel.com/web"
)

// The locations below copy fosite's WriteAuthorizeResponse and
// WriteAuthorizeError (v0.49.0, authorize_write.go and authorize_error.go),
// which write to an http.ResponseWriter, so the browser routes can answer with
// them their own way. They cover only the default, query and fragment response
// modes: pear's clients list no others (see GetResponseModes), so fosite
// rejects form_post before a response is written, and pear configures no
// response-mode extension. TestAuthorizeResponsesMatchFosite catches drift
// when fosite is upgraded.

// successLocation is where the browser goes with resp, back at the client.
func successLocation(ar fosite.AuthorizeRequester, resp fosite.AuthorizeResponder) string {
	// fosite changes the request's own URL in place; a copy leaves it alone.
	redir := *ar.GetRedirectURI()
	params := resp.GetParameters()
	if ar.GetResponseMode() == fosite.ResponseModeFragment {
		// The endpoint URI MUST NOT include a fragment component.
		redir.Fragment = ""
		loc := redir.String()
		if len(params) > 0 {
			loc += "#" + params.Encode()
		}
		return loc
	}
	q := redir.Query()
	for k := range params {
		q.Set(k, params.Get(k))
	}
	redir.RawQuery = q.Encode()
	return redir.String()
}

// errorLocation is where the browser goes with rfc, back at the client, whose
// redirect URI must be valid.
func errorLocation(ar fosite.AuthorizeRequester, rfc *fosite.RFC6749Error, issuer string) string {
	redir := *ar.GetRedirectURI()
	// The endpoint URI MUST NOT include a fragment component.
	redir.Fragment = ""
	v := rfc.ToValues()
	v.Set("state", ar.GetState())
	v.Set("iss", issuer) // RFC 9207, which fosite leaves out
	if ar.GetResponseMode() == fosite.ResponseModeFragment {
		return redir.String() + "#" + v.Encode()
	}
	// fosite keeps both the error's values and the URI's own, even for a key
	// they share.
	for key, values := range redir.Query() {
		for _, value := range values {
			v.Add(key, value)
		}
	}
	redir.RawQuery = v.Encode()
	return redir.String()
}

// authorizeRedirect returns the redirect that sends the browser back to the
// client with resp.
func authorizeRedirect(
	ar fosite.AuthorizeRequester,
	resp fosite.AuthorizeResponder,
) *web.Response {
	res := respond(Answer{Location: successLocation(ar, resp)})
	for k := range resp.GetHeader() {
		res.WithHeader(k, resp.GetHeader().Get(k))
	}
	return res
}

// authorizeError answers a request that failed with err.
func (o *OAuthServer) authorizeError(
	ctx context.Context, ar fosite.AuthorizeRequester, err error,
) *web.Response {
	var req *Request
	if ar != nil {
		req = &Request{AuthorizeRequester: ar, Door: doorOf(ar.GetClient(), ATProto)}
	}
	return respond(o.Refuse(ctx, req, err))
}

// respond shows the browser the answer to its request.
func respond(a Answer) *web.Response {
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
// itself, but answers any other request with a 303 as fosite does.
func leave(loc string) *web.Response {
	return inertia.Location(loc).Then(func(_ *web.Request, res *web.Response) error {
		if res.Status == http.StatusFound {
			res.Status = http.StatusSeeOther
		}
		return nil
	})
}
