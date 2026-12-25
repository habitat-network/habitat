package oauthserver

import (
	"context"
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
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/signin"
)

// msgRequestExpired is what a sign-in step shows when its request is gone,
// or belongs to another browser.
const msgRequestExpired = "This sign-in request expired. Go back to the app you came from and try again."

// These reach people through the Error page or a form field, so they say what
// went wrong in their terms rather than the server's.
const (
	// msgAccountNotFound is shown when an authorize request's login hint
	// doesn't resolve to an account.
	msgAccountNotFound = "We couldn't find that account. Check the handle and try again."
	// msgClientMismatch is shown when an authorize request names a different
	// app than the one that started it.
	msgClientMismatch = "This sign-in request belongs to a different app. Go back to the app you came from and try again."
	// msgClientInvalid is shown when the app's client metadata breaks the
	// rules for atproto clients.
	msgClientInvalid = "This app isn't set up correctly, so you can't sign in to it. Contact the app's developer."
	// msgHandleNotFound is the opensocial handle field's error for a handle
	// that doesn't resolve.
	msgHandleNotFound = "We couldn't find that handle. Check it and try again."
)

// BrowserRoutes registers the browser half of pear's OAuth flows and the
// sign-in pages on rt, a router whose routes run with sessions, CSRF
// protection and Inertia (see webui.New). Every handler that reads or writes
// flow state is here, since only a Kernel route can reach the session.
func (o *OAuthServer) BrowserRoutes(rt *routing.Router) {
	// GET only. Accepting a client's POST is optional (RFC 6749, section 3.1),
	// and the browser would leave the session cookie out of it.
	rt.Get("/oauth/authorize", o.authorize)
	rt.Get("/oauth-callback", o.callback)
	rt.Post("/oauth/consent", o.consent)
	rt.Post("/oauth/consent/deny", o.denyConsent)
	rt.Post("/oauth/opensocial", o.opensocial)
	if o.groupCreator != nil {
		rt.Post("/oauth/create-group", o.createGroup)
	}
	rt.Get(MCPAuthorizePath, o.mcpAuthorize)
	rt.Post(MCPAuthorizeSubmitPath, o.mcpAuthorizeSubmit)

	rt.Get(consentPath, o.consentPage)
	rt.Get(opensocialPath, o.opensocialPage)
	rt.Get(createGroupPath, o.createGroupPage)
	rt.Get(MCPAuthorizePagePath, o.mcpPage)
	rt.Get(disambiguationPath, o.disambiguatePage)

	o.connections.Routes(rt)
	o.signin.Routes(rt)
	rt.Post(signin.PagePath, o.sessionSignIn)
}

// refuseInvalidClient is checkClientMetadata for an authorize request made in
// the browser. A non-nil response means stop: it is the Error page, since a
// client whose document is wrong isn't one to redirect to.
func refuseInvalidClient(ctx context.Context, c fosite.Client) *web.Response {
	if err := checkClientMetadata(c); err != nil {
		slog.WarnContext(ctx, "refuse client with invalid metadata",
			"client_id", c.GetID(), "err", err)
		return web.Abortf(http.StatusBadRequest, msgClientInvalid)
	}
	return nil
}

// pagePath is the URL of the sign-in page at path for the request requestKey
// names, such as /ui/login/consent?request=<key>.
func pagePath(path, requestKey string) string {
	return path + "?" + url.Values{"request": {requestKey}}.Encode()
}

// pageRequest returns the request requestKey names, for a sign-in page or
// form, if this browser owns it and it hasn't expired. A non-nil response
// means stop.
func (o *OAuthServer) pageRequest(
	r *web.Request, requestKey string,
) (fosite.AuthorizeRequester, *web.Response) {
	ctx := r.Context()
	if requestKey == "" || !o.flows.owns(ctx, requestKey, signin.Browser(r)) {
		return nil, web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	requester, err := o.storage.GetPARSession(ctx, requestKey)
	if err != nil {
		return nil, web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	if stop := refuseRedirect(ctx, requester); stop != nil {
		return nil, stop
	}
	return requester, nil
}

// pageRequestOf is pageRequest for a page, which names its request in the
// URL's request parameter.
func (o *OAuthServer) pageRequestOf(
	r *web.Request,
) (string, fosite.AuthorizeRequester, *web.Response) {
	requestKey := r.URL.Query().Get("request")
	requester, stop := o.pageRequest(r, requestKey)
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

// display returns how the requester's client presents itself, or nothing for
// a client that has no presentation fields.
func display(requester fosite.AuthorizeRequester) clientDisplay {
	if c, ok := requester.GetClient().(clientDisplay); ok {
		return c
	}
	return noDisplay{}
}

// webLink is uri if a page can link to it as another site's, or else nothing.
func webLink(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || isRefusedRedirect(uri) {
		return ""
	}
	return uri
}

type noDisplay struct{}

func (noDisplay) displayName() string { return "" }
func (noDisplay) displayURI() string  { return "" }
func (noDisplay) logoURI() string     { return "" }
func (noDisplay) tosURI() string      { return "" }
func (noDisplay) policyURI() string   { return "" }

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
func (o *OAuthServer) consentPage(r *web.Request) *web.Response {
	requestKey := r.URL.Query().Get("request")
	requester, proof, stop := o.consentRequest(r, requestKey)
	if stop != nil {
		return stop
	}
	grantable, stop := o.grantableScopes(
		r.Context(), proof.Subject, proof.Authorizer, requester.GetRequestedScopes(),
	)
	if stop != nil {
		return stop
	}
	entries, err := o.connections.Entries(r.Context(), proof.Subject, proof.Authorizer, grantable)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list credentials: %w", err)
	}
	// Not nil, which the page would get as null.
	scopes := append([]string{}, grantable.Granted...)
	client, c := requester.GetClient(), display(requester)
	shown := scopes
	audience := grantedAudience(client, requester.GetRequestedAudience(), scopes, o.mcpResource())
	if len(audience) > 0 && !scope.HasMCP(scopes) {
		// A registered client's token works at /mcp without an MCP scope, so
		// describe that access too.
		shown = append(slices.Clone(scopes), scope.MCP)
	}
	described, spaceTypes := scope.Describe(shown)
	target := ""
	if _, registered := client.(*dynamicClient); registered {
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
		"clientId":    client.GetID(),
		"clientName":  c.displayName(),
		"clientUri":   c.displayURI(),
		"logoUri":     c.logoURI(),
		"tosUri":      webLink(c.tosURI()),
		"policyUri":   webLink(c.policyURI()),

		"redirectTarget": target,
	}
	if failed, ok := connections.TakeFailure(r); ok {
		props["credentialError"] = failed
	}
	return inertia.Render("login/consent", props)
}

// opensocialPage asks which member signs in for the group the request is
// for.
func (o *OAuthServer) opensocialPage(r *web.Request) *web.Response {
	ctx := r.Context()
	requestKey, requester, stop := o.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	profile, err := o.groups.About(ctx, subjectOf(requester))
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to get profile: %w", err)
	}
	c := display(requester)
	hint := o.flows.hint(ctx, requestKey, signin.Browser(r))
	return inertia.Render("login/opensocial", inertia.Props{
		"request":     requestKey,
		"orgProfile":  profile,
		"clientName":  c.displayName(),
		"clientUri":   c.displayURI(),
		"logoUri":     c.logoURI(),
		"member":      hint.Display,
		"memberFixed": hint.fixed(),
	})
}

// createGroupPage asks for the group a prompt=create request creates, and
// who creates it.
func (o *OAuthServer) createGroupPage(r *web.Request) *web.Response {
	requestKey, requester, stop := o.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	if o.groupCreator == nil || !asksToCreate(requester) {
		return web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	c := display(requester)
	hint := o.flows.hint(r.Context(), requestKey, signin.Browser(r))
	return inertia.Render("login/create-group", inertia.Props{
		"request":      requestKey,
		"clientName":   c.displayName(),
		"clientUri":    c.displayURI(),
		"logoUri":      c.logoURI(),
		"creator":      hint.Display,
		"creatorFixed": hint.fixed(),
	})
}

// mcpPage asks an MCP client's user for their handle, prefilled with the
// hint mcpAuthorize saved.
func (o *OAuthServer) mcpPage(r *web.Request) *web.Response {
	requestKey, requester, stop := o.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	return inertia.Render("login/mcp", inertia.Props{
		"request":        requestKey,
		"clientName":     display(requester).displayName(),
		"loginHint":      o.flows.hint(r.Context(), requestKey, signin.Browser(r)).Display,
		"redirectTarget": redirectTarget(requester),
	})
}

// disambiguatePage asks who is signing in, for a request that didn't say. It
// sends the answer back to /oauth/authorize as a GET form.
func (o *OAuthServer) disambiguatePage(r *web.Request) *web.Response {
	requestKey, _, stop := o.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	return inertia.Render("login/disambiguate", inertia.Props{"request": requestKey})
}
