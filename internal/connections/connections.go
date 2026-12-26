// Package connections offers, narrows and connects the credentials an app asks
// for. A page starts a connection with [Service.Connect], and this package
// serves the callback providers send the browser back to. It also serves the
// pages apps link to so that a member connects an account or an org enters its
// own client for a provider's app. It knows nothing about OAuth requests, only
// which path to go back to. The credential store itself is
// internal/credentials.
package connections

import (
	"context"
	"net/url"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/routing"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/signin"
)

// Store is what this package needs from the credential store.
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
	// MemberConnectOptionFor is ConnectOptionFor for a member's own connection.
	MemberConnectOptionFor(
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

// Roles answers who is in an org, what their roles there let them do with
// credentials, and which apps it uses.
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
	// HasAppAccess reports whether group has an app-access record for clientID.
	HasAppAccess(ctx context.Context, group syntax.DID, clientID string) (bool, error)
}

// RedirectURIs returns the redirect URIs of the app clientID names. It may
// fetch the URL that clientID is.
type RedirectURIs func(ctx context.Context, clientID string) ([]string, error)

// Grantable is the split of a request's scopes for one session.
type Grantable struct {
	// Granted is what the session may carry.
	Granted []string
	// Withheld is the requested credential scopes the authorizer's roles do
	// not allow at all.
	Withheld []string
}

// Target is what a connection is made for, and where the browser goes after.
type Target struct {
	Org, Member syntax.DID
	// Return is a path on pear. Its page shows TakeFailure when connecting failed.
	Return string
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
	// redirectURIs looks up the client of an app a page may send people back to.
	redirectURIs RedirectURIs
	// people says who is signed in to a browser.
	people *signin.Service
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
//   - roles: says who is in an org, what their roles let them do with its
//     credentials, and which apps it uses
//   - redirectURIs: looks up where a page may send people back to
//   - people: says who is signed in to a browser
//   - kv: the store package authorize keeps its flow state in, before any
//     namespace of its own
//   - issuer: pear's origin
func New(
	store Store, providers Providers, roles Roles, redirectURIs RedirectURIs,
	people *signin.Service, kv keyval.Store, issuer string,
) *Service {
	return &Service{
		store:        store,
		providers:    providers,
		roles:        roles,
		redirectURIs: redirectURIs,
		people:       people,
		flows:        kv.Namespace(flowNamespace),
		issuer:       issuer,
	}
}

// Routes registers the callback of providers, the connection page and the
// client page on rt, a router whose routes run with sessions, CSRF protection
// and Inertia (see webui.New).
func (s *Service) Routes(rt *routing.Router) {
	rt.Get(credentialCallbackPath, s.credentialCallback)

	rt.Get(connectPagePath, s.connectPage)
	rt.Post(connectPagePath, s.connectPageSubmit)
	rt.Get(finishPath, s.finishStep)
	rt.Get(clientPagePath, s.clientPage)
	rt.Post(clientPagePath, s.clientPageSubmit)
}
