package authorize

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/ory/fosite"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"golang.org/x/net/idna"

	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/signin"
)

// msgRequestExpired is what a sign-in step shows when its request is gone,
// or belongs to another browser.
const msgRequestExpired = "This sign-in request expired. Go back to the app you came from and try again."

// These reach people through the Error page or a form field, so they say what
// went wrong in their terms rather than the server's.
const (
	// msgClientMismatch is shown when an authorize request names a different
	// app than the one that started it.
	msgClientMismatch = "This sign-in request belongs to a different app. Go back to the app you came from and try again."
	// msgClientMissing is shown when an authorize request with a request_uri
	// doesn't say which app it is for.
	msgClientMissing = "This sign-in link is incomplete. Go back to the app you came from and try again."
	// msgClientInvalid is shown when the app's client metadata breaks the
	// rules for atproto clients.
	msgClientInvalid = "This app isn't set up correctly, so you can't sign in to it. Contact the app's developer."
	// msgClientUnavailable is shown when a request that is still there can't go on
	// because its app can't be looked up, which may be only for now.
	msgClientUnavailable = "pear couldn't load this app's details. Reload this page in a moment to try again."
	// msgNeedsCookies is shown to a browser that didn't send its cookie back.
	msgNeedsCookies = "Signing in needs cookies. Allow them for this site, then go back to the app you came from and try again."
)

// Routes registers the authorization endpoints and pages, and those of signin
// and connections, on rt, a router whose routes run with sessions, CSRF
// protection and Inertia (see webui.New). Every handler that reads or writes
// flow state is here, since only a Kernel route can reach the session.
func (s *Service) Routes(rt *routing.Router) {
	// GET only. Accepting a client's POST is optional (RFC 6749, section 3.1),
	// and the browser would leave the session cookie out of it.
	rt.Get("/oauth/authorize", s.authorizeAt(oauthserver.ATProto))
	rt.Get(oauthserver.MCPAuthorizePath, s.authorizeAt(oauthserver.MCP))
	rt.Get(resumePath, s.resume)

	rt.Get(accountPath, s.accountPage)
	rt.Post(accountPath, s.account)
	rt.Get(memberPath, s.memberPage)
	rt.Post(memberPath, s.member)
	rt.Get(createGroupPath, s.createGroupPage)
	rt.Post(createGroupPath, s.createGroup)
	rt.Get(consentPath, s.consentPage)
	rt.Post(consentPath, s.consent)
	rt.Post(denyPath, s.denyConsent)
	rt.Post(connectPath, s.connectCredential)

	s.connections.Routes(rt)
	s.signin.Routes(rt)
}

// refuseUnopened answers a request OpenRequest failed on with err. A client
// whose document is wrong isn't one to redirect to, so that is the Error page.
func (s *Service) refuseUnopened(
	ctx context.Context,
	req *oauthserver.Request,
	err error,
) *web.Response {
	if errors.Is(err, oauthserver.ErrInvalidClient) {
		slog.WarnContext(ctx, "refuse client with invalid metadata",
			"client_id", req.Client().ID, "err", err)
		return web.Abortf(http.StatusBadRequest, msgClientInvalid)
	}
	return respond(s.server.Refuse(ctx, req, err))
}

// resumePath is where people come back to a request after signing in for it.
const resumePath = "/ui/authorize"

// pagePath is the URL of the page at path for the interaction id names, such as
// /ui/authorize/consent?request=<id>.
func pagePath(path, id string) string {
	return path + "?" + url.Values{"request": {id}}.Encode()
}

// expired is the answer to a step of a request that is gone, or isn't this
// browser's.
func expired() *web.Response { return web.Abortf(http.StatusBadRequest, msgRequestExpired) }

// interaction returns the interaction id names, for a page or form, if this
// browser owns it. A non-nil response means stop.
func (s *Service) interaction(r *web.Request, id string) (interaction, *web.Response) {
	i, ok := s.interactions.load(r.Context(), id, signin.Browser(r))
	if !ok {
		return interaction{}, expired()
	}
	return i, nil
}

// replay returns the request i holds, validated again: its client may have
// changed or gone since. A non-nil response means stop.
func (s *Service) replay(
	ctx context.Context, i interaction,
) (*oauthserver.Request, *web.Response) {
	req, err := s.server.ReplayRequest(ctx, i.Door, i.Form)
	if err != nil {
		slog.WarnContext(ctx, "replay authorization request",
			"client_id", i.Form.Get("client_id"), "error", err)
		if errors.Is(err, fosite.ErrInvalidClient) {
			// The interaction is as it was. This is a 400 since the Error page
			// shows no message for a 5xx.
			return nil, web.Abortf(http.StatusBadRequest, msgClientUnavailable)
		}
		return nil, expired()
	}
	return req, nil
}

// The forms below are read with Bind, which takes Laravel's parsed input:
// Inertia's useForm posts JSON, which net/http's FormValue can't see.

// requestForm is a form that only names its request.
type requestForm struct {
	Request string `json:"request"`
}

// consentForm is the consent page's form.
type consentForm struct {
	Request string `json:"request"`
	// Account and Member are who the page was shown for.
	Account string `json:"account"`
	Member  string `json:"member"`
	// Credentials is the connections the member ticked, by credential
	// provider.
	Credentials map[string][]string `json:"credentials"`
}

// handleForm is the account and member pages' form.
type handleForm struct {
	Request string `json:"request"`
	Handle  string `json:"handle"`
}

// groupForm is the create-group page's form.
type groupForm struct {
	Request     string `json:"request"`
	Handle      string `json:"handle"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Creator     string `json:"creator"`
}

// redirectTarget is what a sign-in page names as where the answer goes, since
// a client chooses its own name. It is the host of a web redirect, and the
// scheme and host of a native app's.
func redirectTarget(requester fosite.AuthorizeRequester) string {
	u := requester.GetRedirectURI()
	switch {
	case u.Scheme == "http" || u.Scheme == "https":
		if u.Hostname() == "" {
			// A browser reads https:///evil.example as https://evil.example,
			// so show all of a URI that names no host.
			return asciiText(u.String())
		}
		return asciiHost(u.Hostname())
	case u.Host == "":
		return u.Scheme + ":"
	default:
		return u.Scheme + "://" + strings.Replace(u.Host, u.Hostname(), asciiHost(u.Hostname()), 1)
	}
}

// asciiHost is host as a browser would look it up, so that letters from
// another script can't pass for a domain the person knows, and invisible ones
// can't hide part of it.
func asciiHost(host string) string {
	if !strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII }) {
		return host
	}
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil || ascii == "" {
		return asciiText(host)
	}
	return ascii
}

// asciiText is s with everything but printable ASCII escaped.
func asciiText(s string) string {
	quoted := strconv.QuoteToASCII(s)
	return quoted[1 : len(quoted)-1]
}
