package oauthserver

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/ory/fosite"
	"go.laravel.com/web"
)

// refusedSchemes are the schemes of URLs that a browser would open in pear's own
// page, or that no app answers to. A client can't be sent to one.
var refusedSchemes = []string{
	"javascript", "vbscript", "data", "file", "ftp", "blob", "about",
}

// isRefusedRedirect reports whether a browser would read uri as one with a scheme
// of refusedSchemes, or as a web address that names no site, which it opens
// relative to pear's own page. Browsers ignore letter case, control characters
// and spaces in front, and tabs and line breaks anywhere.
func isRefusedRedirect(uri string) bool {
	uri = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(uri)
	uri = strings.TrimLeftFunc(uri, func(r rune) bool { return r <= ' ' })
	scheme, rest, found := strings.Cut(uri, ":")
	if !found {
		return false
	}
	scheme = strings.ToLower(scheme)
	if scheme == "http" || scheme == "https" {
		// Not by the host Go reads: browsers take that of https:///client.example
		// from the path.
		return !strings.HasPrefix(rest, "//")
	}
	return slices.Contains(refusedSchemes, scheme)
}

// refuseRedirect checks the redirect URI ar uses, not the others its client may
// have. A non-nil response means stop: it is the Error page, since every other
// answer would go to that URI. A saved request is checked again when it is
// resumed, since it may be older than this check.
func refuseRedirect(ctx context.Context, ar fosite.AuthorizeRequester) *web.Response {
	uri := ar.GetRedirectURI()
	if uri == nil || !isRefusedRedirect(uri.String()) {
		return nil
	}
	slog.WarnContext(ctx, "refuse redirect uri",
		"client_id", ar.GetClient().GetID(), "scheme", uri.Scheme)
	return web.Abortf(http.StatusBadRequest, msgClientInvalid)
}
