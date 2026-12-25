package oauthserver

import "github.com/ory/fosite"

// The locations below copy fosite's WriteAuthorizeResponse and
// WriteAuthorizeError (v0.49.0, authorize_write.go and authorize_error.go),
// which write to an http.ResponseWriter, so package authorize can answer the
// browser with them its own way. They cover only the default, query and
// fragment response modes: pear's clients list no others (see
// GetResponseModes), so fosite rejects form_post before a response is written,
// and pear configures no response-mode extension.
// TestAuthorizeResponsesMatchFosite catches drift when fosite is upgraded.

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
