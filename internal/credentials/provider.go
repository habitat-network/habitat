package credentials

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

type ProviderID string

// Params is non-secret data, stored as JSON.
type Params map[string]string

type Credential struct {
	Data            []byte    // provider-defined, opaque to the store
	ExpiresAt       time.Time // access token expiry; zero means it does not expire
	SecretExpiresAt time.Time // long-lived secret expiry; zero means none
}

// HostRule is "api.example.com", or "*.example.com" matching exactly one label.
type HostRule string

// Matches reports whether host (case-insensitive, port ignored) satisfies the
// rule. An empty host, and an empty or bare-wildcard rule, never match.
func (r HostRule) Matches(host string) bool {
	host = strings.ToLower(stripPort(host))
	rule := strings.ToLower(string(r))
	if host == "" || rule == "" || rule == "*" || rule == "*." {
		return false
	}
	if rest, ok := strings.CutPrefix(rule, "*."); ok {
		label, suffix, found := strings.Cut(host, ".")
		return found && label != "" && suffix == rest
	}
	return host == rule
}

func stripPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

// Source is what every provider call receives. Client is the zero Client
// for a provider with no app.
type Source struct {
	Credential Credential
	Params     Params
	Client     Client
}

// SourceAccountID is a source's own ID for an account, as its webhooks name
// it: a Slack team ID, a GitHub App installation ID.
type SourceAccountID string

// AppID names the OAuth app a provider signs in through.
type AppID string

// Authorizer adds a connection's credential to an outgoing request.
type Authorizer interface {
	Authorize(req *http.Request, src Source) error
}

// Provider is one product at one vendor. What it can do is the set of its
// capability fields that are not nil.
type Provider struct {
	ID   ProviderID
	Name string // for people
	App  AppID  // the OAuth app it signs in through; "" for none

	// Private providers serve pear's own gateways. Apps cannot request them
	// and role policies naming them grant nothing.
	Private bool
	// Shareable providers' member connections may be shared, by their
	// member, with the org's connectors: an app's org session may then proxy
	// requests through them (Store.SetShared).
	Shareable bool

	// Hosts the connection's credential may be sent to.
	Hosts func(Params) ([]HostRule, error)
	// MCPURL is the vendor's MCP server that accepts this provider's
	// credential, or "". Its host must be covered by Hosts(nil).
	MCPURL string

	Authorizer Authorizer // required
	// How an account is connected. At least one is set.
	Redirect RedirectConnector
	Form     FormConnector
	// CheckLoginHost refuses a LoginHostParam the provider would not sign in
	// at. Nil when the provider has no choice of host: a caller must then
	// pass none.
	CheckLoginHost func(host string) error

	ClientForm ClientForm // nil: the org cannot supply its own client

	Refresher Refresher
	Exporter  TokenExporter
	// Verifier checks a webhook is the source's (its signature). It does
	// not check whose it is: Habitat's app is every org's, and signs every
	// org's webhooks with one secret, so the store compares the account
	// the webhook names (WebhookEventAccount) with the connection's.
	Verifier WebhookVerifier
	// WebhookAccount is the source's ID of the account a connection holds,
	// as its webhooks name it, or "" for none. An app routes the webhooks
	// of Habitat's shared app by it. Nil when the source's webhooks name no
	// account.
	WebhookAccount func(Params) SourceAccountID
	// WebhookEventAccount is the account a webhook body names, or "" for
	// none. Set exactly when WebhookAccount is: after the Verifier accepts
	// a webhook, the store refuses one that names another account.
	WebhookEventAccount func(body []byte) SourceAccountID
	TLS                 TLSConfigurer
	AfterConnect        ConnectHook
	Disconnecter        Disconnecter
}

type RedirectConnector interface {
	Begin(ctx context.Context, in BeginInput) (redirectURL string, flow []byte, err error)
	Complete(ctx context.Context, in CompleteInput) (Credential, Params, error)
}

type BeginInput struct {
	State, RedirectURI string
	Member             syntax.DID // "" for an org connection
	Params             Params
	Client             Client
}

type CompleteInput struct {
	Flow        []byte
	RedirectURI string
	Callback    url.Values
	Params      Params
	Client      Client
	// HTTPClient makes the provider's token requests.
	HTTPClient *http.Client
}

type Field struct {
	Name, Label      string
	Secret, Optional bool
}

type FormConnector interface {
	Fields() []Field
	Submit(
		ctx context.Context,
		values map[string]string,
		client Client,
	) (Credential, Params, error)
}

// ClientForm lets an org enter its own client for the provider's app.
// Providers sharing an app have ClientForms with equal Fields; compare those,
// since == on a form that holds a slice panics.
type ClientForm interface {
	Fields() []Field
	// Client builds the client from submitted values.
	Client(values map[string]string) (Client, error)
}

// TLSConfigurer supplies a client certificate for the provider's hosts. Only
// the returned config's Certificates and GetClientCertificate are used; server
// verification stays the store's. A nil config presents no certificate.
type TLSConfigurer interface {
	TLSConfig(src Source) (*tls.Config, error)
}

type Refresher interface {
	Refresh(ctx context.Context, client *http.Client, src Source) (Credential, error)
}

type TokenExporter interface {
	AccessToken(
		ctx context.Context,
		src Source,
	) (token, tokenType string, expiresAt time.Time, err error)
}

type WebhookVerifier interface {
	VerifyWebhook(src Source, body []byte, headers http.Header) error
}

type ConnectHook interface {
	AfterConnect(ctx context.Context, client *http.Client, params Params) (Params, error)
}

type Disconnecter interface {
	BeforeDelete(ctx context.Context, client *http.Client, src Source) error
}

var (
	// ErrReauthRequired is returned (wrapped) by a Refresher on invalid_grant.
	ErrReauthRequired   = errors.New("credentials: reauthorization required")
	ErrInvalidSignature = errors.New("credentials: invalid webhook signature")
)

// Registry holds providers by ID.
type Registry struct {
	providers map[ProviderID]Provider
}

// NewRegistry fails on a provider that breaks a rule of Provider: an empty or
// duplicate ID, no Authorizer, no Hosts, no connector, a Redirect connector
// with no App on a provider that is not Private, or an MCPURL whose host
// Hosts(nil) does not cover.
func NewRegistry(providers ...Provider) (*Registry, error) {
	r := &Registry{providers: make(map[ProviderID]Provider, len(providers))}
	for _, p := range providers {
		if err := validate(p); err != nil {
			return nil, err
		}
		if _, dup := r.providers[p.ID]; dup {
			return nil, fmt.Errorf("credentials: duplicate provider ID %q", p.ID)
		}
		r.providers[p.ID] = p
	}
	return r, nil
}

func validate(p Provider) error {
	switch {
	case p.ID == "":
		return errors.New("credentials: provider with empty ID")
	case p.Authorizer == nil:
		return fmt.Errorf("credentials: provider %q has no Authorizer", p.ID)
	case p.Hosts == nil:
		return fmt.Errorf("credentials: provider %q has no Hosts", p.ID)
	case p.Redirect == nil && p.Form == nil:
		return fmt.Errorf("credentials: provider %q has no connector", p.ID)
	case p.Redirect != nil && p.App == "" && !p.Private:
		return fmt.Errorf("credentials: provider %q connects by redirect with no App", p.ID)
	case (p.WebhookAccount == nil) != (p.WebhookEventAccount == nil):
		return fmt.Errorf(
			"credentials: provider %q sets only one of WebhookAccount and WebhookEventAccount",
			p.ID,
		)
	}
	if p.MCPURL == "" {
		return nil
	}
	u, err := url.Parse(p.MCPURL)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("credentials: provider %q has an invalid MCPURL", p.ID)
	}
	rules, err := p.Hosts(nil)
	if err != nil {
		return fmt.Errorf("credentials: provider %q hosts: %w", p.ID, err)
	}
	if !slices.ContainsFunc(rules, func(r HostRule) bool { return r.Matches(u.Host) }) {
		return fmt.Errorf("credentials: provider %q MCPURL host is not in its Hosts", p.ID)
	}
	return nil
}

func (r *Registry) Get(id ProviderID) (Provider, bool) {
	p, ok := r.providers[id]
	return p, ok
}

// All returns the providers in ID order.
func (r *Registry) All() []Provider {
	out := slices.Collect(maps.Values(r.providers))
	slices.SortFunc(out, func(a, b Provider) int {
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out
}

// Requestable reports whether id is a registered provider that is not
// Private: one an app may ask for credentials of, and a role policy may name.
func (r *Registry) Requestable(id ProviderID) bool {
	p, ok := r.providers[id]
	return ok && !p.Private
}
