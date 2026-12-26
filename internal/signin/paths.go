package signin

import (
	"net/url"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// CallbackPath is where login providers send people back to.
const CallbackPath = "/oauth-callback"

// Paths, relative to the origin, of the sign-in page, the account chooser and
// sign-out.
const (
	PagePath    = "/ui/session/sign-in"
	ChoosePath  = "/ui/session/choose"
	SignOutPath = "/ui/session/sign-out"
)

// SafeReturn is raw, re-serialized, if it is a path on pear, else "/". Its
// result stays a path on pear however often it is parsed and written again.
func SafeReturn(raw string) string {
	u, ok := parseLocalPath(raw)
	if !ok {
		return "/"
	}
	// Writing u again can re-escape its path, turning a "%2F" into a slash, so
	// what will be sent is judged too.
	written := u.String()
	if _, ok := parseLocalPath(written); !ok {
		return "/"
	}
	return written
}

// parseLocalPath parses raw, reporting whether it names a path on this site.
func parseLocalPath(raw string) (*url.URL, bool) {
	// A browser reads "//host" and "/\host" as another site.
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") ||
		strings.HasPrefix(raw, `/\`) {
		return nil, false
	}
	// Parse also refuses control characters, which a browser would strip,
	// turning "/\t/host" into "//host".
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return nil, false
	}
	return u, true
}

// PageURL is the sign-in page that comes back to returnPath.
func PageURL(returnPath, loginHint string) string {
	query := url.Values{"return": {returnPath}}
	if loginHint != "" {
		query.Set("login_hint", loginHint)
	}
	return PagePath + "?" + query.Encode()
}

// WithLoginHint is path with its login_hint query value set to did, or
// removed when did is "". Like SafeReturn, it is "/" for anything that would
// not be a path on pear.
func WithLoginHint(path string, did syntax.DID) string {
	u, err := url.Parse(path)
	if err != nil {
		// Callers pass what SafeReturn returned, which always parses.
		return "/"
	}
	query := u.Query()
	if did == "" {
		query.Del("login_hint")
	} else {
		query.Set("login_hint", did.String())
	}
	u.RawQuery = query.Encode()
	return SafeReturn(u.String())
}
