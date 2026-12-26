package oauthserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/ory/fosite"
)

// redirectLocation is where a response of fosite's sends the browser. write is
// the fosite method that writes it. Package authorize answers the browser its
// own way, so the rest of the response isn't used.
func redirectLocation(write func(http.ResponseWriter)) (string, error) {
	rec := httptest.NewRecorder()
	write(rec)
	location := rec.Header().Get("Location")
	if location == "" {
		return "", fmt.Errorf("fosite answered with status %d and no location", rec.Code)
	}
	return location, nil
}

// redirectRequest is a request as fosite's authorize response writers get it.
type redirectRequest struct{ fosite.AuthorizeRequester }

// GetRedirectURI returns a copy, since the writers change the URL they get.
func (r redirectRequest) GetRedirectURI() *url.URL {
	redirect := *r.AuthorizeRequester.GetRedirectURI()
	return &redirect
}

// GetResponseMode is never form_post, which fosite answers with a page rather
// than a redirect. No client may use it, but the request that is refused for
// asking still names it.
func (r redirectRequest) GetResponseMode() fosite.ResponseModeType {
	if mode := r.AuthorizeRequester.GetResponseMode(); mode != fosite.ResponseModeFormPost {
		return mode
	}
	return fosite.ResponseModeDefault
}

// withIssuer adds RFC 9207's iss, which fosite leaves out of errors, to the
// location of one. It goes first, before any iss the redirect URI has.
func withIssuer(location, issuer string, mode fosite.ResponseModeType) string {
	separator := "?"
	if mode == fosite.ResponseModeFragment {
		separator = "#"
	}
	redirect, params, _ := strings.Cut(location, separator)
	return redirect + separator + url.Values{"iss": {issuer}}.Encode() + "&" + params
}
