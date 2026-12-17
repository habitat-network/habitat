package oauthserver

import (
	"net/http"
	"net/url"

	"github.com/ory/fosite"
	"go.laravel.com/inertia"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/scope"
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
	// msgHandleNotFound is the opensocial handle field's error for a handle
	// that doesn't resolve.
	msgHandleNotFound = "We couldn't find that handle. Check it and try again."
	// msgNotAGroup is shown when a group sign-in reaches a server that can't
	// look up groups.
	msgNotAGroup = "This account isn't a group, so it can't sign in here."
)

// BrowserCSRFExcept lists the browser routes whose POSTs skip the CSRF check,
// for webui.Options.CSRFExcept. RFC 6749 lets a client POST its authorization
// request, so /oauth/authorize, the flow's entry point, must take POSTs from
// other sites.
var BrowserCSRFExcept = []string{"oauth/authorize"}

// BrowserRoutes registers the browser half of pear's OAuth flows and the
// sign-in pages on rt, a router whose routes run with sessions, CSRF
// protection and Inertia (see webui.New). Every handler that reads or writes
// flow state is here, since only a Kernel route can reach the session.
func (o *OAuthServer) BrowserRoutes(rt *routing.Router) {
	rt.Match([]string{http.MethodGet, http.MethodPost}, "/oauth/authorize", o.authorize)
	rt.Get("/oauth-callback", o.callback)
	rt.Post("/oauth/consent", o.consent)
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
	if requestKey == "" || !o.flows.owns(ctx, requestKey, r.Session().ID()) {
		return nil, web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	requester, err := o.storage.GetPARSession(ctx, requestKey)
	if err != nil {
		return nil, web.Abortf(http.StatusBadRequest, msgRequestExpired)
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
// Inertia's useForm posts JSON, and the native consent form posts
// form-encoded fields, which net/http's FormValue alone would see.

// requestForm is a form that only names its request.
type requestForm struct {
	Request string `json:"request"`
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

type noDisplay struct{}

func (noDisplay) displayName() string { return "" }
func (noDisplay) displayURI() string  { return "" }
func (noDisplay) logoURI() string     { return "" }
func (noDisplay) tosURI() string      { return "" }
func (noDisplay) policyURI() string   { return "" }

// consentPage shows the access the request asks for, to the account that
// just signed in for it.
func (o *OAuthServer) consentPage(r *web.Request) *web.Response {
	requestKey, requester, stop := o.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	proof, stop := o.consentProof(r, requestKey, requester)
	if stop != nil {
		return stop
	}
	scopes, stop := o.grantableScopes(
		r.Context(), proof.Subject, proof.Authorizer, requester.GetRequestedScopes(),
	)
	if stop != nil {
		return stop
	}
	c := display(requester)
	described, spaceTypes := scope.Describe(scopes)
	return inertia.Render("login/consent", inertia.Props{
		"request":    requestKey,
		"csrfToken":  r.Session().Token(),
		"scopes":     scopes,
		"described":  described,
		"spaceTypes": spaceTypes,
		"clientId":   requester.GetClient().GetID(),
		"clientName": c.displayName(),
		"clientUri":  c.displayURI(),
		"logoUri":    c.logoURI(),
		"tosUri":     c.tosURI(),
		"policyUri":  c.policyURI(),
	})
}

// opensocialPage asks which member signs in for the group the request is
// for.
func (o *OAuthServer) opensocialPage(r *web.Request) *web.Response {
	ctx := r.Context()
	requestKey, requester, stop := o.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	if o.groups == nil {
		return web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	profile, err := o.groups.About(ctx, groupOf(requester))
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to get profile: %w", err)
	}
	c := display(requester)
	hint := o.flows.hint(ctx, requestKey, r.Session().ID())
	return inertia.Render("login/opensocial", inertia.Props{
		"request":     requestKey,
		"orgProfile":  profile,
		"clientName":  c.displayName(),
		"clientUri":   c.displayURI(),
		"logoUri":     c.logoURI(),
		"member":      hint.Display,
		"memberFixed": hint.Fixed,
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
	hint := o.flows.hint(r.Context(), requestKey, r.Session().ID())
	return inertia.Render("login/create-group", inertia.Props{
		"request":      requestKey,
		"clientName":   c.displayName(),
		"clientUri":    c.displayURI(),
		"logoUri":      c.logoURI(),
		"creator":      hint.Display,
		"creatorFixed": hint.Fixed,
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
		"request":    requestKey,
		"clientName": display(requester).displayName(),
		"loginHint":  o.flows.hint(r.Context(), requestKey, r.Session().ID()).Display,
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
