package credentials

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type ProviderID string

// Params is non-secret data, stored as JSON.
type Params map[string]string

// IntegrationSecret is provider-defined and opaque to the store.
type IntegrationSecret []byte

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

// Source is what every provider call receives.
type Source struct {
	Credential  Credential
	Params      Params
	Integration IntegrationConfig
}

type IntegrationConfig struct {
	ClientID string
	Scopes   []string
	Secret   IntegrationSecret
	Config   Params // non-secret provider settings, e.g. header name
}

type Provider interface {
	ID() ProviderID
	Hosts(params Params, config Params) ([]HostRule, error)
	Authorize(req *http.Request, src Source) error
}

type RedirectConnector interface {
	Begin(ctx context.Context, in BeginInput) (redirectURL string, flow []byte, err error)
	Complete(ctx context.Context, in CompleteInput) (Credential, Params, error)
}

type BeginInput struct {
	State, RedirectURI string
	Params             Params
	Integration        IntegrationConfig
}

type CompleteInput struct {
	Flow        []byte
	RedirectURI string
	Callback    url.Values
	Params      Params
	Integration IntegrationConfig
	Client      *http.Client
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
		integration IntegrationConfig,
	) (Credential, Params, error)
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

// NewRegistry fails on an empty or duplicate provider ID.
func NewRegistry(providers ...Provider) (*Registry, error) {
	r := &Registry{providers: make(map[ProviderID]Provider, len(providers))}
	for _, p := range providers {
		id := p.ID()
		if id == "" {
			return nil, errors.New("credentials: provider with empty ID")
		}
		if _, dup := r.providers[id]; dup {
			return nil, fmt.Errorf("credentials: duplicate provider ID %q", id)
		}
		r.providers[id] = p
	}
	return r, nil
}

func (r *Registry) Get(id ProviderID) (Provider, bool) {
	p, ok := r.providers[id]
	return p, ok
}

// Requestable reports whether id is a registered provider an app may ask for
// credentials of, and a role policy may name: one whose ID is a domain.
// Providers with other IDs (mcp, generic-api-key, ollama) are used by pear
// itself.
func (r *Registry) Requestable(id ProviderID) bool {
	if _, ok := r.providers[id]; !ok {
		return false
	}
	return strings.Contains(string(id), ".")
}
