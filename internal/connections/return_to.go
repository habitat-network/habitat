package connections

import (
	"context"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/credentials"
)

// returnCode tells the app why a member came back without a connection.
type returnCode string

const (
	returnCancelled returnCode = "cancelled"
	returnDenied    returnCode = "denied"
	returnExpired   returnCode = "expired"
	returnFailed    returnCode = "failed"
)

// validReturn is returnTo, re-serialized, if clientID is an app org already
// uses and returnTo shares an origin with one of that client's redirect URIs;
// else "".
func (s *Service) validReturn(
	ctx context.Context, org syntax.DID, clientID, returnTo string,
) string {
	u, ok := parseReturnTo(returnTo)
	if !ok {
		return ""
	}
	// Writing u again can re-escape it, so what will be sent is what is judged.
	written := u.String()
	sent, ok := parseReturnTo(written)
	if !ok {
		return ""
	}
	// Anyone can put any client in a link, so one org doesn't use isn't looked up.
	used, err := s.roles.HasAppAccess(ctx, org, clientID)
	if err != nil {
		slog.WarnContext(ctx, "check app access for return_to", "client_id", clientID, "err", err)
		return ""
	}
	if !used {
		return ""
	}
	redirects, err := s.redirectURIs(ctx, clientID)
	if err != nil {
		slog.WarnContext(ctx, "get redirect uris for return_to", "client_id", clientID, "err", err)
		return ""
	}
	if !slices.ContainsFunc(redirects, func(raw string) bool {
		redirect, err := url.Parse(raw)
		return err == nil && redirect.Scheme == sent.Scheme &&
			strings.EqualFold(redirect.Host, sent.Host)
	}) {
		return ""
	}
	return written
}

// parseReturnTo parses raw, reporting whether it is a URL a member could be
// sent back to: https, or http to this machine, without userinfo.
func parseReturnTo(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" {
		return nil, false
	}
	// A browser maps some non-ASCII hosts to other names than lower-casing
	// does, so they can't be compared. A registered one is in punycode.
	if strings.ContainsFunc(u.Host, func(r rune) bool { return r > unicode.MaxASCII }) {
		return nil, false
	}
	switch u.Scheme {
	case "https":
		return u, true
	case "http":
		return u, isLoopbackHost(u.Hostname())
	}
	return nil, false
}

// finishURL is returnTo with pear's result set, replacing any connection,
// provider or error keys the app sent. code "" means success. It is "" when
// there is nowhere to return to.
func finishURL(
	returnTo string,
	conn credentials.ConnectionID,
	provider credentials.ProviderID,
	code returnCode,
) string {
	if returnTo == "" {
		return ""
	}
	u, err := url.Parse(returnTo)
	if err != nil {
		// Callers pass what validReturn returned, which always parses.
		return ""
	}
	query := u.Query()
	query.Del("connection")
	query.Del("provider")
	query.Del("error")
	if code != "" {
		query.Set("error", string(code))
	} else if conn != "" {
		query.Set("connection", string(conn))
	}
	if provider != "" {
		query.Set("provider", string(provider))
	}
	u.RawQuery = query.Encode()
	return u.String()
}

// isLoopbackHost reports whether host, without a port, names this machine.
func isLoopbackHost(host string) bool {
	switch host {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}
