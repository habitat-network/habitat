package authorize

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/ory/fosite"
	"go.laravel.com/inertia"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"golang.org/x/net/idna"

	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/scope"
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
	// msgClientInvalid is shown when the app's client metadata breaks the
	// rules for atproto clients.
	msgClientInvalid = "This app isn't set up correctly, so you can't sign in to it. Contact the app's developer."
	// msgLoginMismatch is shown when the request is no longer for who signed in
	// for it, or their sign-in isn't the one it waits for.
	msgLoginMismatch = "login no longer matches the authorization request"
)

// Routes registers the authorization endpoints and pages, and those of signin
// and connections, on rt, a router whose routes run with sessions, CSRF
// protection and Inertia (see webui.New). Every handler that reads or writes
// flow state is here, since only a Kernel route can reach the session.
func (s *Service) Routes(rt *routing.Router) {
	// GET only. Accepting a client's POST is optional (RFC 6749, section 3.1),
	// and the browser would leave the session cookie out of it.
	rt.Get("/oauth/authorize", s.authorize)
	rt.Post("/oauth/consent", s.consent)
	rt.Post("/oauth/consent/deny", s.denyConsent)
	rt.Post("/oauth/consent/credential", s.connectCredential)
	rt.Post("/oauth/opensocial", s.opensocial)
	if s.groupCreator != nil {
		rt.Post("/oauth/create-group", s.createGroup)
	}
	rt.Get(oauthserver.MCPAuthorizePath, s.mcpAuthorize)
	rt.Post(mcpSubmitPath, s.mcpAuthorizeSubmit)

	rt.Get(resumePath, s.resume)
	rt.Get(consentPath, s.consentPage)
	rt.Get(opensocialPath, s.opensocialPage)
	rt.Get(createGroupPath, s.createGroupPage)
	rt.Get(mcpPagePath, s.mcpPage)
	rt.Get(disambiguationPath, s.disambiguatePage)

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

// pagePath is the URL of the sign-in page at path for the request requestKey
// names, such as /ui/login/consent?request=<key>.
func pagePath(path, requestKey string) string {
	return path + "?" + url.Values{"request": {requestKey}}.Encode()
}

// pageRequest returns the request requestKey names, for a sign-in page or
// form, if this browser owns it and it hasn't expired. A non-nil response
// means stop.
func (s *Service) pageRequest(
	r *web.Request, requestKey string,
) (*oauthserver.Request, *web.Response) {
	ctx := r.Context()
	if requestKey == "" || !s.flows.owns(ctx, requestKey, signin.Browser(r)) {
		return nil, web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	requester, err := s.server.LoadRequest(ctx, requestKey)
	if err != nil {
		return nil, web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	return requester, nil
}

// pageRequestOf is pageRequest for a page, which names its request in the
// URL's request parameter.
func (s *Service) pageRequestOf(
	r *web.Request,
) (string, *oauthserver.Request, *web.Response) {
	requestKey := r.URL.Query().Get("request")
	requester, stop := s.pageRequest(r, requestKey)
	return requestKey, requester, stop
}

// The forms below are read with Bind, which takes Laravel's parsed input:
// Inertia's useForm posts JSON, which net/http's FormValue can't see.

// requestForm is a form that only names its request.
type requestForm struct {
	Request string `json:"request"`
	// Credentials is the connections the member ticked, by credential
	// provider. Only the consent form sends it.
	Credentials map[string][]string `json:"credentials"`
}

// handleForm is the opensocial and MCP handle prompts' form.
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

// consentPage shows the access the request asks for, to the account that
// just signed in for it.
func (s *Service) consentPage(r *web.Request) *web.Response {
	requestKey := r.URL.Query().Get("request")
	requester, proof, stop := s.consentRequest(r, requestKey)
	if stop != nil {
		return stop
	}
	grantable, stop := s.grantableScopes(
		r.Context(), proof.Subject, proof.Authorizer, requester.GetRequestedScopes(),
	)
	if stop != nil {
		return stop
	}
	entries, err := s.connections.Entries(r.Context(), proof.Subject, proof.Authorizer, grantable)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list credentials: %w", err)
	}
	// Not nil, which the page would get as null.
	scopes := append([]string{}, grantable.Granted...)
	client := requester.Client()
	shown := scopes
	if len(s.server.Audience(requester, scopes)) > 0 && !scope.HasMCP(scopes) {
		// A token from the MCP endpoint works at /mcp without an MCP scope, so
		// describe that access too.
		shown = append(slices.Clone(scopes), scope.MCP)
	}
	described, spaceTypes := scope.Describe(shown)
	target := ""
	if client.Registered {
		// Any other client is known by the host of its client ID, which the page
		// shows.
		target = redirectTarget(requester)
	}
	props := inertia.Props{
		"request":     requestKey,
		"scopes":      scopes,
		"described":   described,
		"spaceTypes":  spaceTypes,
		"credentials": entries,
		"clientId":    client.ID,
		"clientName":  client.Name,
		"clientUri":   client.URI,
		"logoUri":     client.LogoURI,
		"tosUri":      client.TosURI,
		"policyUri":   client.PolicyURI,

		"redirectTarget": target,
	}
	if failed, ok := connections.TakeFailure(r); ok {
		props["credentialError"] = failed
	}
	return inertia.Render("login/consent", props)
}

// opensocialPage asks which member signs in for the group the request is
// for.
func (s *Service) opensocialPage(r *web.Request) *web.Response {
	ctx := r.Context()
	requestKey, requester, stop := s.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	profile, err := s.groups.About(ctx, subjectOf(requester))
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to get profile: %w", err)
	}
	c := requester.Client()
	hint := s.flows.hint(ctx, requestKey, signin.Browser(r))
	return inertia.Render("login/opensocial", inertia.Props{
		"request":     requestKey,
		"orgProfile":  profile,
		"clientName":  c.Name,
		"clientUri":   c.URI,
		"logoUri":     c.LogoURI,
		"member":      hint.Display,
		"memberFixed": hint.fixed(),
	})
}

// createGroupPage asks for the group a prompt=create request creates, and
// who creates it.
func (s *Service) createGroupPage(r *web.Request) *web.Response {
	requestKey, requester, stop := s.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	if s.groupCreator == nil || !asksToCreate(requester) {
		return web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	c := requester.Client()
	hint := s.flows.hint(r.Context(), requestKey, signin.Browser(r))
	return inertia.Render("login/create-group", inertia.Props{
		"request":      requestKey,
		"clientName":   c.Name,
		"clientUri":    c.URI,
		"logoUri":      c.LogoURI,
		"creator":      hint.Display,
		"creatorFixed": hint.fixed(),
	})
}

// mcpPage asks an MCP client's user for their handle, prefilled with the
// hint mcpAuthorize saved.
func (s *Service) mcpPage(r *web.Request) *web.Response {
	requestKey, requester, stop := s.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	return inertia.Render("login/mcp", inertia.Props{
		"request":        requestKey,
		"clientName":     requester.Client().Name,
		"loginHint":      s.flows.hint(r.Context(), requestKey, signin.Browser(r)).Display,
		"redirectTarget": redirectTarget(requester),
	})
}

// disambiguatePage asks who is signing in, for a request that didn't say. It
// sends the answer back to /oauth/authorize as a GET form.
func (s *Service) disambiguatePage(r *web.Request) *web.Response {
	requestKey, _, stop := s.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	return inertia.Render("login/disambiguate", inertia.Props{"request": requestKey})
}
