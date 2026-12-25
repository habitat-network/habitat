// Package authorize is the part of pear's OAuth flows a person's browser
// visits: the authorization endpoints, for atproto and MCP clients, and the
// pages where someone says who they are and approves what an app asks for.
//
// Each request is one stored interaction, and nextStep decides from it what the
// request needs next. Package oauthserver speaks the protocol: it validates the
// request and issues the code. Packages signin and connections serve the sign-in
// and credential pages on the way.
package authorize

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ory/fosite"
	"go.laravel.com/web"
	"go.opentelemetry.io/otel/metric"

	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/habitat-network/habitat/internal/webui"
)

const (
	accountPath     = "/ui/authorize/account"
	memberPath      = "/ui/authorize/member"
	createGroupPath = "/ui/authorize/create-group"
	consentPath     = "/ui/authorize/consent"
	denyPath        = consentPath + "/deny"
	connectPath     = consentPath + "/credential"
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

	// interactions holds the requests in progress.
	interactions *interactionStore
}

// New returns a Service.
//
//   - people and conns: the services whose pages are served along with these
//   - creator: creates groups for prompt=create; nil turns that off
//   - dir: resolves the login hints pages are prefilled with
//   - kv: keeps the requests in progress, under namespaces of this package's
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
		interactions: newInteractionStore(kv),
	}, nil
}

// authorizeAt processes the authorization requests that clients send browsers to
// door with. The browser owns the request from then on. OAuth-specific errors
// are returned in the OAuth error format.
func (s *Service) authorizeAt(door oauthserver.Door) web.Handler {
	return func(r *web.Request) *web.Response {
		var i interaction
		var stop *web.Response
		if door == oauthserver.ATProto && r.URL.Query().Get("request_uri") != "" {
			i, stop = s.pushedInteraction(r)
		} else {
			i, stop = s.newInteraction(r, door)
		}
		if stop != nil {
			return stop
		}
		return s.next(r, i)
	}
}

// newInteraction opens the request r's URL describes. A non-nil response means
// stop.
func (s *Service) newInteraction(
	r *web.Request, door oauthserver.Door,
) (interaction, *web.Response) {
	ctx := r.Context()
	params := r.URL.Query()
	hint := params.Get("login_hint")
	var did syntax.DID
	if door == oauthserver.ATProto {
		if params.Get("response_type") != "code" {
			return interaction{}, expired()
		}
		hint = cmp.Or(hint, params.Get("handle"))
		var err error
		if did, err = s.signin.Resolve(ctx, hint); err != nil {
			return interaction{}, web.Abortf(http.StatusBadRequest, signin.MsgAccountNotFound)
		}
	}
	req, err := s.server.OpenRequest(ctx, door, params)
	if err != nil {
		return interaction{}, s.refuseUnopened(ctx, req, err)
	}
	i := interaction{
		ID: utils.RandomNonce(24), Browser: signin.Browser(r),
		Door: door, Form: req.Form(), Hint: hint,
	}
	if s.asksToCreate(i) {
		i.Named = s.namedBy(ctx, cmp.Or(did.String(), hint))
	} else {
		i.Account = did
	}
	if err := s.interactions.create(ctx, i); err != nil {
		return interaction{}, s.notCreated(ctx, err)
	}
	return i, nil
}

// pushedInteraction returns the interaction of the pushed request r's URL
// names, which the first browser to load it opens. Loading it again carries on.
// A non-nil response means stop.
//
// Of the URL's other parameters only client_id counts, and login_hint, which may
// say who is signing in for the account the client pushed.
func (s *Service) pushedInteraction(r *web.Request) (interaction, *web.Response) {
	params := r.URL.Query()
	id, clientID := params.Get("request_uri"), params.Get("client_id")
	if clientID == "" {
		return interaction{}, respond(s.server.Refuse(r.Context(), nil,
			fosite.ErrInvalidRequest.WithHint("The 'client_id' parameter is required.")))
	}
	if !oauthserver.IsPushedRequestURI(id) {
		return interaction{}, expired()
	}
	if !signin.HasBrowser(r) {
		return interaction{}, giveCookie(r)
	}
	i, ok := s.interactions.load(r.Context(), id, signin.Browser(r))
	if !ok {
		var stop *web.Response
		if i, stop = s.openPushed(r, id, clientID); stop != nil {
			return interaction{}, stop
		}
	}
	if i.Form.Get("client_id") != clientID {
		return interaction{}, web.Abortf(http.StatusBadRequest, msgClientMismatch)
	}
	return i, nil
}

// cookieCheck is the parameter that marks the second load of a pushed request,
// the one that has to bring a cookie.
const cookieCheck = "cookie_check"

// giveCookie sends a browser without a session to the same URL again. A pushed
// request belongs to the browser that opens it, so the browser gets its cookie
// first: if it drops this answer, nothing is lost.
func giveCookie(r *web.Request) *web.Response {
	params := r.URL.Query()
	if params.Has(cookieCheck) {
		return web.Abortf(http.StatusBadRequest, msgNeedsCookies)
	}
	signin.Browser(r) // creates the session the cookie is for
	params.Set(cookieCheck, "1")
	return webui.SeeOther(r.URL.Path + "?" + params.Encode())
}

// openPushed opens the request pushed as id, which has no interaction yet, or
// waits for the one another load is making of it. A non-nil response means stop.
func (s *Service) openPushed(
	r *web.Request, id, clientID string,
) (interaction, *web.Response) {
	// The pushed request is gone once it is opened, so opening it is finished
	// even if the browser gives up on this load.
	ctx := context.WithoutCancel(r.Context())
	for {
		claim, err := s.interactions.openings.take(ctx, id)
		if err == nil {
			return s.openClaimed(ctx, r, claim, clientID)
		}
		if !errors.Is(err, keyval.ErrAlreadyExists) {
			return interaction{}, s.notCreated(ctx, err)
		}
		var i interaction
		var ok bool
		if !poll(r.Context(), s.interactions.openings.wait(), func() bool {
			i, ok = s.interactions.load(r.Context(), id, signin.Browser(r))
			return ok || !s.interactions.openings.taken(r.Context(), id)
		}) {
			return interaction{}, expired()
		}
		if ok {
			return i, nil
		}
	}
}

// openClaimed is openPushed for the load that has the claim on opening the
// request. It gives the claim up, whatever came of it.
func (s *Service) openClaimed(
	ctx context.Context, r *web.Request, opening claim, clientID string,
) (interaction, *web.Response) {
	defer opening.release(ctx)
	id, browser := opening.id, signin.Browser(r)
	// Another load may have opened it since this one looked.
	if i, ok := s.interactions.load(ctx, id, browser); ok {
		return i, nil
	}
	limited, cancel := opening.limit(ctx)
	defer cancel()
	req, err := s.server.OpenRequest(limited, oauthserver.ATProto, url.Values{
		"request_uri": {id}, "client_id": {clientID},
	})
	switch {
	case errors.Is(err, fosite.ErrInvalidRequestURI):
		return interaction{}, expired()
	case errors.Is(err, oauthserver.ErrPushedUnavailable):
		slog.WarnContext(ctx, "open pushed request", "client_id", clientID, "error", err)
		return interaction{}, web.Abortf(http.StatusBadRequest, msgClientUnavailable)
	case errors.Is(err, oauthserver.ErrClientMismatch):
		return interaction{}, web.Abortf(http.StatusBadRequest, msgClientMismatch)
	case err != nil:
		return interaction{}, s.refuseUnopened(ctx, req, err)
	}
	form := req.Form()
	urlHint, hint := r.URL.Query().Get("login_hint"), form.Get("login_hint")
	i := interaction{
		ID: id, Browser: browser, Door: oauthserver.ATProto, Form: form,
		Hint: cmp.Or(hint, urlHint, r.URL.Query().Get("handle")),
	}
	did, err := s.signin.Resolve(limited, hint)
	if err != nil {
		// It named someone when it was pushed, so it is still worth showing.
		slog.WarnContext(ctx, "resolve pushed login hint", "error", err)
	}
	if s.asksToCreate(i) {
		i.Named = s.namedBy(limited, cmp.Or(urlHint, did.String(), hint))
	} else {
		i.Account, i.Named = did, s.namedBy(limited, urlHint)
	}
	// Not on limited: if the lookups took all its time, what they didn't find is
	// asked for, but the request isn't lost.
	err = s.interactions.create(ctx, i)
	if errors.Is(err, keyval.ErrAlreadyExists) {
		// This claim had run out, and the load that took the next was first.
		first, ok := s.interactions.load(ctx, id, browser)
		if !ok {
			return interaction{}, expired()
		}
		return first, nil
	}
	if err != nil {
		return interaction{}, s.notCreated(ctx, err)
	}
	return i, nil
}

func (s *Service) notCreated(ctx context.Context, err error) *web.Response {
	s.metrics.authorizeErr(ctx, err, "save_hint")
	return web.Abortf(http.StatusInternalServerError, "failed to save request: %w", err)
}

// namedBy returns who hint, a login_hint, names. Only a handle or DID counts,
// never a work email, which would provision an identity. It says who a page
// shows, and nothing more: the person still signs in as themselves.
func (s *Service) namedBy(ctx context.Context, hint string) named {
	atid, err := syntax.ParseAtIdentifier(hint)
	if err != nil {
		return named{}
	}
	by := named{Display: atid.String(), DID: atid.DID()}
	id, err := s.directory.Lookup(ctx, atid)
	switch {
	case err != nil && by.DID == "":
		return named{}
	case err != nil:
		// Unresolved now, but a DID still names one account.
	case id.Handle.IsInvalidHandle():
		by = named{Display: id.DID.String(), DID: id.DID}
	default:
		by = named{Display: id.Handle.String(), DID: id.DID}
	}
	// A group can't sign in, so the person may put someone else in its place.
	group, err := s.groups.IsGroup(ctx, by.DID)
	if err != nil {
		slog.WarnContext(ctx, "check whether a login hint names a group", "error", err)
	}
	by.Fixed = err == nil && !group
	return by
}

// resume takes a browser that comes back from signing in, or loads the page
// again, to whatever its request needs by now.
func (s *Service) resume(r *web.Request) *web.Response {
	i, stop := s.interaction(r, r.URL.Query().Get("request"))
	if stop != nil {
		return stop
	}
	return s.next(r, i)
}
