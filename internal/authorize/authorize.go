// Package authorize is the part of pear's OAuth flows a person's browser
// visits: the authorization endpoints, for atproto and MCP clients, and the
// pages where someone says who they are and approves what an app asks for.
//
// It decides what a request needs next. Package oauthserver speaks the
// protocol: it reads the request and issues the code. Packages signin and
// connections serve the sign-in and credential pages on the way.
package authorize

import (
	"cmp"
	"context"
	"errors"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ory/fosite"
	"go.laravel.com/web"
	"go.opentelemetry.io/otel/metric"

	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

const (
	disambiguationPath = "/ui/login/disambiguate"
	consentPath        = "/ui/login/consent"
	opensocialPath     = "/ui/login/opensocial"
	createGroupPath    = "/ui/login/create-group"
)

// Service takes people through authorization requests.
type Service struct {
	metrics *metrics

	// server reads requests, and answers the client.
	server *oauthserver.OAuthServer
	// signin signs people in, and keeps who is signed in to a browser.
	signin *signin.Service
	// connections offers, narrows and connects the credentials apps ask for.
	connections *connections.Service
	// groups serves Atmosphere Groups.
	groups Groups
	// groupCreator creates groups for prompt=create; nil turns it off.
	groupCreator GroupCreator
	directory    identity.Directory

	// flows holds the state of authorization requests in the browser.
	flows *flowStore
}

// New returns a Service.
//
//   - people and conns: the services whose pages are served along with these
//   - creator: creates groups for prompt=create; nil turns that off
//   - dir: resolves the login hints pages are prefilled with
//   - kv: keeps the state of requests in the browser, under a namespace of this
//     package's. It must be the store server got: a request in progress has its
//     state in both.
func New(
	server *oauthserver.OAuthServer, people *signin.Service, conns *connections.Service,
	groups Groups, creator GroupCreator, dir identity.Directory,
	kv keyval.Store, meter metric.Meter,
) (*Service, error) {
	metrics, err := newMetrics(meter)
	if err != nil {
		return nil, err
	}
	return &Service{
		metrics:      metrics,
		server:       server,
		signin:       people,
		connections:  conns,
		groups:       groups,
		groupCreator: creator,
		directory:    dir,
		flows:        newFlowStore(kv),
	}, nil
}

type loginProof struct {
	RequestKey string     `json:"r"`
	Subject    syntax.DID `json:"s"`
	Authorizer syntax.DID `json:"a,omitempty"`
}

// person is who proved who they are: a group's authorizer, else the subject.
func (p loginProof) person() syntax.DID { return cmp.Or(p.Authorizer, p.Subject) }

// authorize processes OAuth 2.0 authorization requests from the client.
//
// It validates the request, or finds the one the client pushed, and binds it to
// this browser. The user is then sent to sign in with their login provider,
// which brings them back to resume. Three kinds of request go to a page of
// pear's first: one to create a group, one that doesn't say who is signing in,
// and one for a group, which a member signs in for.
//
// OAuth-specific errors are returned in the OAuth error format.
func (s *Service) authorize(r *web.Request) *web.Response {
	ctx := r.Context()
	requester, requestKey, stop := s.retrieveAuthorizeRequest(r)
	if stop != nil {
		return stop
	}
	if asksToCreate(requester) && s.groupCreator != nil {
		hint := s.signInHintFor(r.Request, requester, "")
		if err := s.flows.saveHint(ctx, requestKey, signin.Browser(r), hint); err != nil {
			s.metrics.authorizeErr(ctx, err, "save_hint")
			return web.Abortf(http.StatusInternalServerError, "failed to save hint: %w", err)
		}
		return webui.SeeOther(pagePath(createGroupPath, requestKey))
	}
	did := syntax.DID(requester.GetSession().GetSubject())
	if did == "" {
		return webui.SeeOther(pagePath(disambiguationPath, requestKey))
	}
	isGroupAccount, err := s.isGroupAccount(ctx, did)
	if err != nil {
		s.metrics.authorizeErr(ctx, err, "check_group_account")
		return web.Abortf(http.StatusInternalServerError, "failed to check group account: %w", err)
	}
	if isGroupAccount {
		hint := s.signInHintFor(r.Request, requester, did)
		if err := s.flows.saveHint(ctx, requestKey, signin.Browser(r), hint); err != nil {
			s.metrics.authorizeErr(ctx, err, "save_hint")
			return web.Abortf(http.StatusInternalServerError, "failed to save hint: %w", err)
		}
		return webui.SeeOther(pagePath(opensocialPath, requestKey))
	}
	res, err := s.startSignIn(r, requestKey, signInStep{Subject: did})
	if err != nil {
		s.metrics.authorizeErr(ctx, err, "begin_login")
		return web.Abortf(http.StatusInternalServerError, "failed to begin login: %w", err)
	}
	s.metrics.authorizeSuccess(ctx)
	return res
}

// retrieveAuthorizeRequest finds the authorization request r continues, and
// its key, and binds the request to this browser's session so the latest
// browser to start a request is the one that finishes it. A non-nil response
// means stop.
func (s *Service) retrieveAuthorizeRequest(
	r *web.Request,
) (*oauthserver.Request, string, *web.Response) {
	ctx := r.Context()
	// nil until it is known without reading it back, which would fetch the
	// client's metadata again.
	var requester *oauthserver.Request
	requestKey := r.FormValue("request_uri")
	// A pushed request was validated when it was pushed. It is used as it is
	// stored, and never given to fosite with the URL's parameters, which would
	// mix the two. The URL may still name who is asked to sign in
	// (disambiguation).
	if requestKey == "" && r.FormValue("response_type") == "code" {
		// non-par authorize requests start with /oauth/authorize with a "code" response_type
		loginHint := r.URL.Query().Get("login_hint")
		if loginHint == "" {
			loginHint = r.URL.Query().Get("handle")
		}
		did, err := s.signin.Resolve(ctx, loginHint)
		if err != nil {
			return nil, "", web.Abortf(http.StatusBadRequest, signin.MsgAccountNotFound)
		}
		requester, err = s.server.OpenRequest(ctx, oauthserver.ATProto, r.Form)
		if err != nil {
			return nil, "", s.refuseUnopened(ctx, requester, err)
		}
		requester.SetSession(&fosite.DefaultSession{Subject: did.String()})
		// for non-par, create a fake PAR session to persist it
		requestKey = requester.GetID()
		if err := s.server.SaveRequest(ctx, requestKey, requester); err != nil {
			return nil, "", web.Abortf(
				http.StatusInternalServerError, "failed to save request session: %w", err,
			)
		}
	}
	if requestKey == "" {
		return nil, "", web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	if r.FormValue("disambiguation") != "" {
		did, err := s.signin.Resolve(ctx, r.FormValue("disambiguation"))
		if err != nil {
			return nil, "", web.Abortf(http.StatusBadRequest, signin.MsgAccountNotFound)
		}
		if err := s.server.SetRequestSubject(ctx, requestKey, did); err != nil {
			return nil, "", web.Abortf(
				http.StatusInternalServerError, "failed to update PAR subject: %w", err,
			)
		}
		requester = nil
	}
	if requester == nil {
		var err error
		if requester, err = s.server.LoadRequest(ctx, requestKey); err != nil {
			return nil, "", web.Abortf(http.StatusBadRequest, msgRequestExpired)
		}
	}
	if r.FormValue("client_id") != "" {
		if r.FormValue("client_id") != requester.GetClient().GetID() {
			return nil, "", web.Abortf(http.StatusBadRequest, msgClientMismatch)
		}
	}
	if err := s.flows.bind(ctx, requestKey, signin.Browser(r)); err != nil {
		return nil, "", web.Abortf(
			http.StatusInternalServerError,
			"failed to bind request: %w",
			err,
		)
	}
	return requester, requestKey, nil
}

// consent processes the user's approval of the requested OAuth scopes, sent
// by the consent page's form for the request its request field names. It:
//  1. Grants all requested scopes
//  2. Creates the OAuth authorization response, redirecting the user agent
//     back to the client application with an authorization code.
func (s *Service) consent(r *web.Request) *web.Response {
	form, err := r.Bind[requestForm]()
	if err != nil {
		return web.Fail(err)
	}
	requester, proof, stop := s.consentRequest(r, form.Request)
	if stop != nil {
		return stop
	}
	return s.finishAuthorize(r, form.Request, requester, proof.Authorizer, form.Credentials)
}

// denyConsent answers the client that the user denied its request, sent by the
// consent page for the request its request field names. Unlike consent it
// doesn't check who is signed in: a request may always be turned down in the
// browser it belongs to.
func (s *Service) denyConsent(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[requestForm]()
	if err != nil {
		return web.Fail(err)
	}
	requester, stop := s.pageRequest(r, form.Request)
	if stop != nil {
		return stop
	}
	if err := s.server.DropRequest(ctx, form.Request); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to delete request: %w", err)
	}
	return respond(s.server.Refuse(ctx, requester, fosite.ErrAccessDenied.WithHint(
		"The user denied the request.",
	)))
}

// consentRequest is pageRequest for the consent page and its forms, which also
// need who signed in for the request (see consentProof).
func (s *Service) consentRequest(
	r *web.Request, requestKey string,
) (*oauthserver.Request, loginProof, *web.Response) {
	requester, stop := s.pageRequest(r, requestKey)
	if stop != nil {
		return nil, loginProof{}, stop
	}
	proof, stop := s.consentProof(r, requestKey, requester)
	return requester, proof, stop
}

// consentProof returns who signed in for requestKey in this browser, if they
// are still signed in and may approve it. A non-nil response means stop.
func (s *Service) consentProof(
	r *web.Request, requestKey string, requester *oauthserver.Request,
) (loginProof, *web.Response) {
	ctx := r.Context()
	proof, ok := s.flows.proof(ctx, requestKey, signin.Browser(r))
	// The proof outlasts their sign-in, so that is checked too.
	if !ok || proof.Subject == "" || !s.signin.IsSignedIn(r, proof.person()) {
		return loginProof{}, web.Abortf(
			http.StatusUnauthorized,
			"complete sign-in before approving access",
		)
	}
	if requester.GetSession().GetSubject() != proof.Subject.String() {
		return loginProof{}, web.Abortf(http.StatusBadRequest, msgLoginMismatch)
	}
	if proof.Authorizer != "" {
		if stop := s.requireGroupAuthorizer(ctx, proof.Subject, proof.Authorizer); stop != nil {
			return loginProof{}, stop
		}
	}
	return proof, nil
}

// finishAuthorize ends the request: it forgets it, grants what it asked for, as
// far as the subject and the member's choice allow, and sends the browser back
// to the client with a code. chosen is the connections the member ticked for
// each credential provider; see [connections.Service.Narrow].
func (s *Service) finishAuthorize(
	r *web.Request,
	requestKey string,
	requester *oauthserver.Request,
	authorizer syntax.DID,
	chosen map[string][]string,
) *web.Response {
	ctx := r.Context()
	subject, err := syntax.ParseDID(requester.GetSession().GetSubject())
	if err != nil {
		s.metrics.callbackErr(ctx, err, "parse_did")
		return web.Abortf(http.StatusInternalServerError, "failed to parse stored subject: %w", err)
	}
	grantable, stop := s.grantableScopes(
		ctx, subject, authorizer, requester.GetRequestedScopes(),
	)
	if stop != nil {
		return stop
	}
	scopes, stop := s.narrowedScopes(ctx, subject, grantable, chosen)
	if stop != nil {
		return stop
	}
	if err := s.server.DropRequest(ctx, requestKey); err != nil {
		s.metrics.callbackErr(ctx, err, "delete_request")
		return web.Abortf(http.StatusInternalServerError, "failed to delete request: %w", err)
	}

	answer, err := s.server.Approve(ctx, requester, oauthserver.Approval{
		Subject: subject, Authorizer: authorizer, Scopes: scopes,
	})
	if err != nil {
		s.metrics.callbackErr(ctx, err, fositeErrReason(err))
		return web.Abortf(http.StatusInternalServerError, "failed to create response: %w", err)
	}
	s.metrics.callbackSuccess()
	return respond(answer)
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

// subjectOf returns the account requester is for: a person, or the group a
// group sign-in request is for.
func subjectOf(requester fosite.AuthorizeRequester) syntax.DID {
	return syntax.DID(requester.GetSession().GetSubject())
}

// opensocial takes the member signing in for a group from the opensocial
// page, and sends them to sign in with their login provider.
func (s *Service) opensocial(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[handleForm]()
	if err != nil {
		return web.Fail(err)
	}
	requestKey := form.Request
	requester, stop := s.pageRequest(r, requestKey)
	if stop != nil {
		return stop
	}
	page := pagePath(opensocialPath, requestKey)
	orgDID := subjectOf(requester)
	// The client named the member signing in: that's who signs in.
	memberID := s.flows.hint(ctx, requestKey, signin.Browser(r)).DID
	if memberID == "" {
		// The page leaves the field optional in the browser so an empty
		// submit lands here and gets a message beside the field, rather than
		// the Error page requireGroupAuthorizer would show.
		var message string
		memberID, message = s.signin.ReadHandle(ctx, form.Handle)
		if message != "" {
			return webui.FormError(page, "handle", message)
		}
	}
	if stop := s.requireGroupAuthorizer(ctx, orgDID, memberID); stop != nil {
		return stop
	}
	res, err := s.startSignIn(r, requestKey, signInStep{Subject: orgDID, Authorizer: memberID})
	if err != nil {
		return signInNotStarted(ctx, page, "handle", err)
	}
	return res
}

func (s *Service) requireGroupAuthorizer(
	ctx context.Context,
	group, authorizer syntax.DID,
) *web.Response {
	if authorizer == "" {
		return web.Abortf(http.StatusUnauthorized, "sign in with an admin account")
	}
	member, err := s.groups.IsMember(ctx, group, authorizer)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to check membership: %w", err)
	}
	if !member {
		return web.Abortf(http.StatusUnauthorized, "not a member of this group")
	}
	return nil
}
