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
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/web"
	"go.opentelemetry.io/otel/metric"

	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/utils"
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
		i, stop := s.open(r, door)
		if stop != nil {
			return stop
		}
		return s.next(r, i)
	}
}

// open opens the request r's URL describes, or the pushed one it names, which
// works once. A non-nil response means stop.
//
// Beside a pushed request only client_id counts, and login_hint, which may say
// who is signing in for the account the client pushed.
func (s *Service) open(r *web.Request, door oauthserver.Door) (interaction, *web.Response) {
	ctx := r.Context()
	params := r.URL.Query()
	pushed := door == oauthserver.ATProto && params.Get("request_uri") != ""
	if door == oauthserver.ATProto && !pushed && params.Get("response_type") != "code" {
		return interaction{}, expired()
	}
	req, err := s.server.OpenRequest(ctx, door, params)
	if err != nil {
		return interaction{}, s.refuseUnopened(ctx, req, err)
	}
	form := req.Form()
	hint, signer := form.Get("login_hint"), ""
	if pushed {
		signer = params.Get("login_hint")
	} else if door == oauthserver.ATProto {
		hint = cmp.Or(hint, params.Get("handle"))
	}
	var did syntax.DID
	if door == oauthserver.ATProto {
		did, err = s.signin.Resolve(ctx, hint)
		if err != nil && !pushed {
			return interaction{}, web.Abortf(http.StatusBadRequest, signin.MsgAccountNotFound)
		}
		if err != nil {
			// It named someone when it was pushed, so it is still worth showing.
			slog.WarnContext(ctx, "resolve pushed login hint", "error", err)
		}
	}
	i := interaction{
		ID: utils.RandomNonce(24), Browser: signin.Browser(r),
		Door: door, Form: form, Hint: cmp.Or(hint, signer),
	}
	if s.asksToCreate(i) {
		i.Named = s.namedBy(ctx, cmp.Or(signer, did.String(), hint))
	} else {
		i.Account, i.Named = did, s.namedBy(ctx, signer)
	}
	if err := s.interactions.create(ctx, i); err != nil {
		s.metrics.authorizeErr(ctx, err, "save_hint")
		return interaction{}, web.Abortf(
			http.StatusInternalServerError, "failed to save request: %w", err,
		)
	}
	return i, nil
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
