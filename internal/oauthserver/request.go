package oauthserver

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ory/fosite"
)

// Door is which set of authorization endpoints a request came through.
type Door string

const (
	ATProto Door = "atproto"
	MCP     Door = "mcp"
)

// doorOf is the door of a request from client that came through door. A client
// registered with pear is an MCP client, whichever endpoint it used.
func doorOf(client fosite.Client, door Door) Door {
	if isRegistered(client) {
		return MCP
	}
	return door
}

// Request is an authorization request. Its Door is MCP for a client registered
// with pear, whichever endpoint it used.
type Request struct {
	fosite.AuthorizeRequester
	Door Door
}

// ClientInfo is how a client presents itself. Only ID is always set.
type ClientInfo struct {
	ID, Name, URI, LogoURI, TosURI, PolicyURI string
	// Registered is set for a client registered with pear. Any other is known by
	// the host of its ID, the URL of its metadata document.
	Registered bool
}

// Client is how the request's client presents itself.
func (r *Request) Client() ClientInfo {
	if c, ok := r.GetClient().(*client); ok {
		return c.info
	}
	// fosite's stand-in, on a request whose client it couldn't get.
	return ClientInfo{ID: r.GetClient().GetID()}
}

// ErrInvalidClient means the client's metadata document breaks the rules, so it
// isn't one to redirect to, or that the request's redirect URI isn't (see
// IsRefusedRedirect).
var ErrInvalidClient = errors.New("client metadata document breaks the rules")

// ErrClientMismatch means a pushed request was opened with the client_id of
// another client.
var ErrClientMismatch = errors.New("request was pushed by another client")

// replayable is form without what is only good for sending it once: the
// request_uri it was opened with, and the client's credentials.
func replayable(form url.Values) url.Values {
	form = maps.Clone(form)
	for _, param := range []string{
		"request_uri", "client_assertion", "client_assertion_type", "client_secret",
	} {
		form.Del(param)
	}
	return form
}

// Form is the validated request's parameters, enough to replay it. It has no
// request_uri and no client credentials.
func (r *Request) Form() url.Values { return replayable(r.GetRequestForm()) }

// RedirectURIs returns the redirect URIs of the client clientID names, which
// may be registered with pear or described by the document at that URL. The
// caller checks first that clientID is worth fetching.
func (o *OAuthServer) RedirectURIs(ctx context.Context, clientID string) ([]string, error) {
	client, err := o.storage.GetClient(ctx, clientID)
	if err != nil {
		return nil, err
	}
	return client.GetRedirectURIs(), nil
}

// OpenRequest validates the authorization request params describe. On an error
// it may still return the request, for Refuse. With ErrInvalidClient it always
// does, to say which client it was.
//
// With a request_uri it opens the request pushed as that, and of the other
// parameters reads only client_id. That works once: fosite.ErrInvalidRequestURI
// means the request expired or was opened before.
func (o *OAuthServer) OpenRequest(
	ctx context.Context, door Door, params url.Values,
) (*Request, error) {
	params = maps.Clone(params)
	switch {
	case params.Get("request_uri") == "":
		if door == ATProto {
			o.normalizeLoopbackRedirect(ctx, params)
		}
	case door == MCP:
		// There are no pushed requests here, and fosite would mix one with the
		// parameters of this one.
		return nil, fosite.ErrInvalidRequest.WithHint(
			"The 'request_uri' parameter is not supported.",
		)
	default:
		var err error
		if params, err = o.takePushed(
			ctx, params.Get("request_uri"), params.Get("client_id"),
		); err != nil {
			return nil, err
		}
	}
	req, err := o.ReplayRequest(ctx, door, params)
	if err != nil {
		return req, err
	}
	// Only the MCP door lets a client choose its audience, with resource. What
	// it names is kept as fosite's own audience parameter, which replaying reads
	// back. One the client sent is dropped, since it isn't checked as resource
	// is.
	form := req.GetRequestForm()
	form.Del("audience")
	var audience fosite.Arguments
	if door == MCP {
		if audience, err = o.checkMCPRequest(ctx, form); err != nil {
			return req, err
		}
		for _, resource := range audience {
			form.Set("audience", resource)
		}
	}
	req.SetRequestedAudience(audience)
	return req, nil
}

// pushedRequestPrefix starts the request_uri of every pushed request.
const pushedRequestPrefix = "urn:ietf:params:oauth:request_uri:"

// takePushed returns the parameters of the request pushed as requestURI, which
// is gone after that, also when clientID isn't the client that pushed it.
func (o *OAuthServer) takePushed(
	ctx context.Context, requestURI, clientID string,
) (url.Values, error) {
	if !strings.HasPrefix(requestURI, pushedRequestPrefix) {
		// fosite would ignore some of these, and read the other parameters
		// instead.
		return nil, fosite.ErrInvalidRequestURI
	}
	pushed, err := o.provider.NewAuthorizeRequest(ctx, &http.Request{Form: url.Values{
		"request_uri": {requestURI}, "client_id": {clientID},
	}})
	if errors.Is(err, fosite.ErrInvalidRequest) {
		return nil, fmt.Errorf("%w: %w", ErrClientMismatch, err)
	}
	if err != nil {
		return nil, err
	}
	return replayable(pushed.GetRequestForm()), nil
}

// ReplayRequest validates a request again from its Form. On an error it may
// still return the request, as OpenRequest does.
func (o *OAuthServer) ReplayRequest(
	ctx context.Context, door Door, form url.Values,
) (*Request, error) {
	if err := checkToken(form.Get("request"), fosite.ErrInvalidRequestObject); err != nil {
		return nil, err
	}
	// fosite only reads the form.
	ar, err := o.provider.NewAuthorizeRequest(ctx, &http.Request{Form: maps.Clone(form)})
	req := &Request{AuthorizeRequester: ar, Door: doorOf(ar.GetClient(), door)}
	// Before err, which would be sent to the redirect URI. Only the one the request
	// uses matters, not the others its client may have.
	if uri := ar.GetRedirectURI(); uri != nil && IsRefusedRedirect(uri.String()) {
		return req, fmt.Errorf("%w: refused redirect uri, scheme %q", ErrInvalidClient, uri.Scheme)
	}
	if err != nil {
		return req, err
	}
	// At the MCP endpoint too, a client named by its document's URL must follow
	// atproto's rules, until MCP metadata documents get a rule of their own
	// (stage 5 of the OAuth refactor design).
	if err := checkClientMetadata(req.GetClient()); err != nil {
		return req, fmt.Errorf("%w: %w", ErrInvalidClient, err)
	}
	return req, o.checkScopes(req.GetRequestedScopes())
}

// checkMCPRequest checks what only the MCP endpoint asks of a request, and
// returns the audience it names.
func (o *OAuthServer) checkMCPRequest(
	ctx context.Context, form url.Values,
) (fosite.Arguments, error) {
	var audience fosite.Arguments
	if resource := form.Get("resource"); resource != "" {
		canonical, ok := o.canonicalResource(ctx, resource)
		if !ok {
			return nil, fosite.ErrInvalidRequest.WithHint(
				"The 'resource' parameter does not identify this MCP server.",
			)
		}
		audience = fosite.Arguments{canonical}
	}
	// fosite only validates PKCE when generating the authorize *response*
	// (Approve, after the user signs in), which is too late to tell an MCP
	// client its request was malformed. Check it eagerly here instead.
	if form.Get("code_challenge") == "" || form.Get("code_challenge_method") != "S256" {
		return nil, fosite.ErrInvalidRequest.WithHint(
			"PKCE with the S256 code challenge method is required.",
		)
	}
	return audience, nil
}

// checkScopes is Hooks.CheckScopes, as the OAuth error to answer a request with.
func (o *OAuthServer) checkScopes(requested []string) error {
	if err := o.hooks.CheckScopes(requested); err != nil {
		return fosite.ErrInvalidScope.WithHint(err.Error())
	}
	return nil
}

// Approval is what a person approved.
type Approval struct {
	// Subject is who the session is for. Authorizer is the member who approved
	// it for a group, or "".
	Subject, Authorizer syntax.DID
	Scopes              []string
}

// Answer ends an authorization request.
type Answer struct {
	// Location is where the browser goes next. It is empty when the client's
	// redirect URI can't be trusted, and Error is shown instead.
	Location string
	Error    *fosite.RFC6749Error
}

// Approve issues a code for a, and answers the client with it.
func (o *OAuthServer) Approve(ctx context.Context, req *Request, a Approval) (Answer, error) {
	for _, scope := range a.Scopes {
		req.GrantScope(scope)
	}
	for _, audience := range o.Audience(req, a.Scopes) {
		req.GrantAudience(audience)
	}
	sess := newSession()
	sess.SetSubject(a.Subject.String())
	sess.Authorizer = a.Authorizer.String()
	sess.Door = req.Door
	sess.RedirectURI = req.GetRequestForm().Get("redirect_uri")
	resp, err := o.provider.NewAuthorizeResponse(ctx, req, sess)
	if err != nil {
		return Answer{}, err
	}
	resp.AddParameter("iss", o.issuerAt(req.Door)) // RFC 9207
	// fosite adds the granted scopes. The token response has them too, and a
	// group's can push the redirect past the 16 KB URL that servers accept.
	resp.GetParameters().Del("scope")
	location, err := redirectLocation(func(w http.ResponseWriter) {
		o.provider.WriteAuthorizeResponse(ctx, w, redirectRequest{req}, resp)
	})
	if err != nil {
		return Answer{}, err
	}
	return Answer{Location: location}, nil
}

// Refuse answers the client that its request ends in err. req is nil when it
// couldn't be read. It logs err, whose debug text the client isn't sent, so
// callers don't. A person's no is an answer rather than a failure, so
// fosite.ErrAccessDenied isn't logged.
func (o *OAuthServer) Refuse(ctx context.Context, req *Request, err error) Answer {
	if !errors.Is(err, fosite.ErrAccessDenied) {
		logError(ctx, err)
	}
	if req != nil && req.IsRedirectURIValid() {
		redirect := redirectRequest{req}
		location, locationErr := redirectLocation(func(w http.ResponseWriter) {
			o.provider.WriteAuthorizeError(ctx, w, redirect, err)
		})
		if locationErr == nil {
			return Answer{
				Location: withIssuer(location, o.issuerAt(req.Door), redirect.GetResponseMode()),
			}
		}
		logError(ctx, locationErr)
	}
	return Answer{Error: fosite.ErrorToRFC6749Error(err).
		WithLegacyFormat(o.config.GetUseLegacyErrorFormat(ctx)).
		WithExposeDebug(o.config.GetSendDebugMessagesToClients(ctx))}
}

// Audience is what a token for req would be meant for if scopes were granted.
func (o *OAuthServer) Audience(req *Request, scopes []string) []string {
	return grantedAudience(req.Door, req.GetRequestedAudience(), scopes, o.mcpResource())
}

// issuerAt is the "iss" this server identifies itself as at door: each door's
// metadata document names its own issuer.
func (o *OAuthServer) issuerAt(door Door) string {
	if door == MCP {
		return o.MCPIssuer()
	}
	return o.issuer
}

// Hooks is what the server asks of the rest of pear.
type Hooks struct {
	// CheckScopes says why no app may be granted requested, or nil.
	CheckScopes func(requested []string) error
	// CheckHint says why a request can't be pushed with a login hint, or nil.
	CheckHint func(ctx context.Context, hint string) error
	// CodeExchanged runs once a client's code is exchanged, before it gets its
	// tokens. An error keeps them from it.
	CodeExchanged func(
		ctx context.Context, subject syntax.DID, clientID string, scopes []string,
	) error
}
