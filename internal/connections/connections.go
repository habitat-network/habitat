// Package connections offers, narrows and connects the credentials an app asks
// for. It owns the form and provider callback that connect a credential during
// consent, and knows nothing about OAuth requests: it reaches a consent request
// through [Consents]. The credential store itself is internal/credentials.
package connections

import (
	"context"
	"net/url"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/scope"
)

// Store is what consent needs from the credential store.
type Store interface {
	ListConnections(ctx context.Context, org, member syntax.DID) ([]credentials.Connection, error)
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
}

// Providers answers which providers an app may request.
type Providers interface {
	Requestable(id credentials.ProviderID) bool
}

// Roles answers what a member's roles in an org let them do with credentials.
type Roles interface {
	// AllowsCredential reports whether actor's roles in group permit action on
	// connection of provider; connection "" asks about every connection.
	AllowsCredential(
		ctx context.Context,
		group, actor syntax.DID,
		provider, connection string,
		action scope.CredentialAction,
	) (bool, error)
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
	consents  Consents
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
//   - roles: says which members manage a provider's credentials
//   - consents: looks up the consent request a connection is made for
//   - kv: the store the OAuth server keeps its flow state in, before any
//     namespace of its own
//   - issuer: pear's origin
func New(
	store Store, providers Providers, roles Roles, consents Consents,
	kv keyval.Store, issuer string,
) *Service {
	return &Service{
		store:     store,
		providers: providers,
		roles:     roles,
		consents:  consents,
		flows:     kv.Namespace(flowNamespace),
		issuer:    issuer,
	}
}

// Routes registers connecting a credential during consent on rt, a router
// whose routes run with sessions, CSRF protection and Inertia (see webui.New).
func (s *Service) Routes(rt *routing.Router) {
	rt.Post("/oauth/consent/credential", s.connectCredential)
	rt.Get(credentialCallbackPath, s.credentialCallback)
}
