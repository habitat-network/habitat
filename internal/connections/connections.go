// Package connections offers, narrows and connects the credentials an app asks
// for. It owns the form and provider callback that connect a credential during
// consent, and the pages apps link to so that a member connects an account or
// an org enters its own client for a provider's app. It knows nothing about
// OAuth requests: it reaches a consent request through [Consents]. The
// credential store itself is internal/credentials.
package connections

import (
	"context"
	"net/url"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/signin"
)

// Store is what consent, the connection page and the client page need from the
// credential store.
type Store interface {
	ListConnections(ctx context.Context, org, member syntax.DID) ([]credentials.Connection, error)
	GetConnection(
		ctx context.Context, org syntax.DID, id credentials.ConnectionID,
	) (credentials.Connection, error)
	Provider(id credentials.ProviderID) (credentials.Provider, bool)
	// OrgClientFor is the org's own client for app, if it has registered one.
	OrgClientFor(
		ctx context.Context, org syntax.DID, app credentials.AppID,
	) (credentials.OrgClient, bool, error)
	ConnectOptionFor(
		ctx context.Context, org syntax.DID, provider credentials.ProviderID,
	) (credentials.ConnectOption, error)
	Supports(provider credentials.ProviderID, action credentials.Action) bool
	// ProviderName is the provider's display name, or "" for an unknown one.
	ProviderName(provider credentials.ProviderID) string
	ConnectWithForm(
		ctx context.Context, in credentials.ConnectInput, values map[string]string,
	) (credentials.Connection, error)
	StartConnection(
		ctx context.Context, in credentials.ConnectInput, redirectURI string,
	) (string, error)
	CompleteConnection(
		ctx context.Context, caller syntax.DID, state string, callback url.Values,
	) (credentials.Connection, error)
	// AppProviders are the providers one client of app serves.
	AppProviders(app credentials.AppID) []credentials.Provider
	PutClient(
		ctx context.Context, org syntax.DID, in credentials.NewClient,
	) (credentials.OrgClient, error)
	ListClientConnections(
		ctx context.Context, org syntax.DID, id credentials.ClientID,
	) ([]credentials.Connection, error)
	OrgClientSecretNames(
		ctx context.Context, org syntax.DID, id credentials.ClientID,
	) ([]string, error)
}

// Providers answers which providers an app may request.
type Providers interface {
	Requestable(id credentials.ProviderID) bool
}

// Roles answers who is in an org and what their roles there let them do with
// credentials.
type Roles interface {
	// IsMember reports whether actor is a confirmed member of group.
	IsMember(ctx context.Context, group, actor syntax.DID) (bool, error)
	// About returns the group's public profile.
	About(ctx context.Context, group syntax.DID) (atgrp_api.OrgAtgrpAbout, error)
	// AllowsCredential reports whether actor's roles in group permit action on
	// connection of provider; connection "" asks about every connection.
	AllowsCredential(
		ctx context.Context,
		group, actor syntax.DID,
		provider, connection string,
		action scope.CredentialAction,
	) (bool, error)
}

// Apps answers which apps an org uses.
type Apps interface {
	// RedirectURIs returns the redirect URIs of the app clientID names, or none
	// if org doesn't use that app. It must not resolve, or fetch, a client that
	// org doesn't use: anyone can put any clientID in a link.
	RedirectURIs(ctx context.Context, org syntax.DID, clientID string) ([]string, error)
}

// Grantable is the split of a request's scopes for one session.
type Grantable struct {
	// Granted is what the session may carry.
	Granted []string
	// Withheld is the requested credential scopes the authorizer's roles do
	// not allow at all.
	Withheld []string
}

// Consent is a consent request a connection is being made for.
type Consent struct {
	// Return is the consent page's path, with its request.
	Return string
	// Org is the org the connection is for, and Member who is making it.
	Org, Member syntax.DID
	// Requested is the scopes the app asks for.
	Requested []string
}

// Consents looks up consent requests. Temporary: stage 3 of the OAuth refactor
// replaces it with a return path.
type Consents interface {
	// Consent returns the request key names if this browser's person may act
	// on it. A non-nil response means stop. When only the request itself has
	// expired, Org and Member are still set beside the response, so a
	// connection already made at the provider can be kept.
	Consent(r *web.Request, key string) (Consent, *web.Response)
	// Grantable splits the scopes c asks for by what its member's roles hold.
	// A non-nil response means stop.
	Grantable(ctx context.Context, c Consent) (Grantable, *web.Response)
}

// Service offers an org's credentials to the apps its members sign in to, and
// connects missing ones.
type Service struct {
	// store lists the connections consent offers; nil grants no credential
	// scope.
	store Store
	// providers says which providers an app may request credential scopes for;
	// nil allows none.
	providers Providers
	roles     Roles
	apps      Apps
	consents  Consents
	// signin says who a page acts as.
	signin *signin.Service
	// flows holds the connections started at a provider, by state.
	flows keyval.Store
	// issuer is pear's origin, which providers send the browser back to.
	issuer string
}

// New returns a Service.
//
//   - store: the org's connections; nil offers none, so no credential scope is
//     granted
//   - providers: the providers an app may request credential scopes for; nil
//     makes every credential scope invalid
//   - roles: says who is in an org, and who manages a provider's credentials
//   - apps: says which apps a page may send people back to
//   - consents: looks up the consent request a connection is made for
//   - people: keeps who is signed in to a browser
//   - kv: the store the OAuth server keeps its flow state in, before any
//     namespace of its own
//   - issuer: pear's origin
func New(
	store Store, providers Providers, roles Roles, apps Apps, consents Consents,
	people *signin.Service, kv keyval.Store, issuer string,
) *Service {
	return &Service{
		store:     store,
		providers: providers,
		roles:     roles,
		apps:      apps,
		consents:  consents,
		signin:    people,
		flows:     kv.Namespace(flowNamespace),
		issuer:    issuer,
	}
}

// Routes registers connecting a credential during consent, the connection page
// and the client page on rt, a router whose routes run with sessions, CSRF
// protection and Inertia (see webui.New).
func (s *Service) Routes(rt *routing.Router) {
	rt.Post("/oauth/consent/credential", s.connectCredential)
	rt.Get(credentialCallbackPath, s.credentialCallback)

	rt.Get(connectPagePath, s.connectPage)
	rt.Post(connectPagePath, s.connectPageSubmit)
	rt.Get(clientPagePath, s.clientPage)
	rt.Post(clientPagePath, s.clientPageSubmit)
}
