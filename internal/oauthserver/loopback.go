package oauthserver

import (
	"context"
	"net"
	"net/url"
	"slices"

	"github.com/ory/fosite"
)

// normalizeLoopbackRedirect rewrites an authorization request's redirect_uri
// with loopbackRedirect.
func (o *OAuthServer) normalizeLoopbackRedirect(ctx context.Context, form url.Values) {
	clientID, raw := form.Get("client_id"), form.Get("redirect_uri")
	// Most requests name another host, and need no lookup of their client here.
	if _, ok := parseLocalhost(raw); clientID == "" || !ok {
		return
	}
	if c, err := o.storage.GetClient(ctx, clientID); err == nil {
		form.Set("redirect_uri", loopbackRedirect(c, raw))
	}
}

// loopbackRedirect returns raw, a redirect URI c sent, with
// http://localhost[:port] rewritten to http://127.0.0.1[:port] when c didn't
// register that exact URI. fosite only applies RFC 8252's ignore-the-port rule to
// loopback IP literals, not the name "localhost", but native clients such as
// Claude Code register http://localhost/callback and http://127.0.0.1/callback
// and then request localhost with an ephemeral port.
func loopbackRedirect(c fosite.Client, raw string) string {
	redirect, ok := parseLocalhost(raw)
	if !ok || slices.Contains(c.GetRedirectURIs(), raw) {
		return raw
	}
	if port := redirect.Port(); port != "" {
		redirect.Host = net.JoinHostPort("127.0.0.1", port)
	} else {
		redirect.Host = "127.0.0.1"
	}
	return redirect.String()
}

// parseLocalhost returns raw parsed, if it is at http://localhost[:port].
func parseLocalhost(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() != "localhost" {
		return nil, false
	}
	return u, true
}

// checkRedirectURI refuses a token request that names another redirect URI
// than its code was asked for with. The one in the session was rewritten with
// loopbackRedirect when the request was, so this one is too. OAuth 2.1, which MCP
// follows, has no redirect_uri here, so a request without one is let through:
// PKCE already ties the code to whoever asked for it. There is also nothing to
// compare with if the authorization request named none, or is from before it was
// stored.
func checkRedirectURI(req fosite.AccessRequester) error {
	want := sessionOf(req).RedirectURI
	got := req.GetRequestForm().Get("redirect_uri")
	if want == "" || got == "" || loopbackRedirect(req.GetClient(), got) == want {
		return nil
	}
	// As fosite says it.
	return fosite.ErrInvalidGrant.WithHint(
		`The "redirect_uri" from this request does not match the one from the authorize request.`,
	)
}
