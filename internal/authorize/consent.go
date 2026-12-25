package authorize

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ory/fosite"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/scope"
)

// atConsent returns the interaction id names, for the consent page and its
// forms, and its request. It checks everything a code for it needs: this browser
// owns it, whoever signs in for it has and still is, and a group's member is
// still one. A request that needs something else first goes on to that. A non-nil
// response means stop.
func (s *Service) atConsent(
	r *web.Request, id string,
) (interaction, *oauthserver.Request, *web.Response) {
	i, stop := s.interaction(r, id)
	if stop != nil {
		return interaction{}, nil, stop
	}
	to, stop := s.stepOf(r, i)
	if stop != nil {
		return interaction{}, nil, stop
	}
	if to != askConsent {
		return interaction{}, nil, s.take(r, i, to)
	}
	if i.Actor != "" {
		if stop := s.requireGroupAuthorizer(r.Context(), i.Account, i.Actor); stop != nil {
			return interaction{}, nil, stop
		}
	}
	req, stop := s.replay(r.Context(), i)
	return i, req, stop
}

// submitted is atConsent for a form of the consent page, which says which
// account and which member of it the page was shown for. If another tab changed
// that since, what the person chose there doesn't count, and they see the page
// for who it is now.
func (s *Service) submitted(
	r *web.Request, id, account, member string,
) (interaction, *oauthserver.Request, *web.Response) {
	i, req, stop := s.atConsent(r, id)
	if stop == nil && (account != i.Account.String() || member != i.Actor.String()) {
		return interaction{}, nil, s.next(r, i)
	}
	return i, req, stop
}

// consentPage shows the access the request asks for, to the account that
// just signed in for it.
func (s *Service) consentPage(r *web.Request) *web.Response {
	i, req, stop := s.atConsent(r, r.URL.Query().Get("request"))
	if stop != nil {
		return stop
	}
	grantable, stop := s.grantableScopes(
		r.Context(), i.Account, i.Actor, req.GetRequestedScopes(),
	)
	if stop != nil {
		return stop
	}
	entries, err := s.connections.Entries(r.Context(), i.Account, i.Actor, grantable)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list credentials: %w", err)
	}
	// Not nil, which the page would get as null.
	scopes := append([]string{}, grantable.Granted...)
	client := req.Client()
	shown := scopes
	if len(s.server.Audience(req, scopes)) > 0 && !scope.HasMCP(scopes) {
		// A token from the MCP endpoint works at /mcp without an MCP scope, so
		// describe that access too.
		shown = append(slices.Clone(scopes), scope.MCP)
	}
	described, spaceTypes := scope.Describe(shown)
	target := ""
	if client.Registered {
		// Any other client is known by the host of its client ID, which the page
		// shows.
		target = redirectTarget(req)
	}
	props := inertia.Props{
		"request": i.ID,
		// Who the page is shown for. Its forms send them back; see submitted.
		"account":     i.Account,
		"member":      i.Actor,
		"scopes":      scopes,
		"described":   described,
		"spaceTypes":  spaceTypes,
		"credentials": entries,
		"clientId":    client.ID,
		"clientName":  client.Name,
		"clientUri":   client.URI,
		"logoUri":     client.LogoURI,
		"tosUri":      webLink(client.TosURI),
		"policyUri":   webLink(client.PolicyURI),

		"redirectTarget": target,
	}
	if failed, ok := connections.TakeFailure(r); ok {
		props["credentialError"] = failed
	}
	return inertia.Render("authorize/consent", props)
}

// webLink is uri if a page can link to it as another site's, or else nothing.
func webLink(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		oauthserver.IsRefusedRedirect(uri) {
		return ""
	}
	return uri
}

// consent takes the user's approval, sent by the consent page's form. It ends
// the request, grants what it asked for as far as the account and the member's
// choice allow, and sends the browser back to the client with a code.
//
// Every request gets here, also one that asks for no scopes: anyone can register
// a client under any name, and send someone a link that signs them in to it, so
// they must see who is asking before it gets a code.
func (s *Service) consent(r *web.Request) *web.Response {
	form, err := r.Bind[consentForm]()
	if err != nil {
		return web.Fail(err)
	}
	i, req, stop := s.submitted(r, form.Request, form.Account, form.Member)
	if stop != nil {
		return stop
	}
	grantable, stop := s.grantableScopes(
		r.Context(), i.Account, i.Actor, req.GetRequestedScopes(),
	)
	if stop != nil {
		return stop
	}
	scopes, stop := s.narrowedScopes(r.Context(), i.Account, grantable, form.Credentials)
	if stop != nil {
		return stop
	}
	// Once the request is over there is no trying again, so a tab that closes
	// now changes nothing.
	ctx := context.WithoutCancel(r.Context())
	if stop := s.ended(ctx, s.interactions.finish(ctx, i)); stop != nil {
		return stop
	}
	answer, err := s.server.Approve(ctx, req, oauthserver.Approval{
		Subject: i.Account, Authorizer: i.Actor, Scopes: scopes,
	})
	if err != nil {
		s.metrics.callbackErr(ctx, err, fositeErrReason(err))
		return web.Abortf(http.StatusInternalServerError, "failed to create response: %w", err)
	}
	s.metrics.callbackSuccess()
	return respond(answer)
}

// denyConsent answers the client that the user denied its request, sent by the
// consent page. Unlike consent it doesn't check who is signed in: a request may
// always be turned down in the browser it belongs to.
func (s *Service) denyConsent(r *web.Request) *web.Response {
	form, err := r.Bind[requestForm]()
	if err != nil {
		return web.Fail(err)
	}
	i, stop := s.interaction(r, form.Request)
	if stop != nil {
		return stop
	}
	req, stop := s.replay(r.Context(), i)
	if stop != nil {
		return stop
	}
	ctx := context.WithoutCancel(r.Context())
	// What another tab changed meanwhile makes no difference to a refusal.
	if stop := s.ended(ctx, s.interactions.end(ctx, i)); stop != nil {
		return stop
	}
	return respond(s.server.Refuse(ctx, req, fosite.ErrAccessDenied.WithHint(
		"The user denied the request.",
	)))
}

// ended turns what came of ending an interaction into a response. Only a caller
// that gets none back may answer the client.
func (s *Service) ended(ctx context.Context, err error) *web.Response {
	if errors.Is(err, keyval.ErrNotFound) {
		return expired()
	}
	if err != nil {
		s.metrics.callbackErr(ctx, err, "delete_request")
		return web.Abortf(http.StatusInternalServerError, "failed to finish request: %w", err)
	}
	return nil
}

// narrowedScopes is the scopes a session carries once the member's choice of
// connections is applied to g's credential scopes. A non-nil response means
// stop: the choice named a connection the member was not offered, or nothing
// remains to grant.
func (s *Service) narrowedScopes(
	ctx context.Context,
	subject syntax.DID,
	g connections.Grantable,
	chosen map[string][]string,
) ([]string, *web.Response) {
	scopes, err := s.connections.Narrow(ctx, subject, g, chosen)
	if errors.Is(err, connections.ErrNotOffered) {
		return nil, web.Abortf(http.StatusBadRequest, "choose from the connections offered")
	}
	if err != nil {
		return nil, web.Abortf(
			http.StatusInternalServerError,
			"failed to list credentials: %w",
			err,
		)
	}
	if len(scopes) == 0 && len(g.Granted) > 0 {
		return nil, web.Abortf(
			http.StatusUnauthorized,
			"your roles grant none of the requested access",
		)
	}
	return scopes, nil
}
