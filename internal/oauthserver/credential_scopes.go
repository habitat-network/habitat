package oauthserver

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/hashicorp/go-retryablehttp"
	"github.com/ory/fosite"

	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/scope"
)

// credentialScopePrefix starts every credential scope.
const credentialScopePrefix = "credential:"

// CredentialProviders answers which providers an app may request.
type CredentialProviders interface {
	Requestable(id credentials.ProviderID) bool
}

// Option configures an [OAuthServer] beyond its required dependencies.
type Option func(*OAuthServer)

// WithCredentialProviders sets the providers an app may request credential
// scopes for. Without it every credential scope is invalid.
func WithCredentialProviders(providers CredentialProviders) Option {
	return func(o *OAuthServer) { o.credentialProviders = providers }
}

// WithOutboundClient sets the client that apps' metadata and keys are fetched
// with. Apps choose those URLs, so c should only reach public addresses (see
// [httpx.NewPublicClient]). Without it any address can be reached.
func WithOutboundClient(c *http.Client) Option {
	return func(o *OAuthServer) {
		o.storage.clientMeta = clientmetadata.NewResolver(clientmetadata.WithClient(c))

		rc := retryablehttp.NewClient()
		rc.HTTPClient = httpx.NewDocumentClient(c)
		rc.RetryMax = 1
		rc.Logger = nil
		o.config.JWKSFetcherStrategy = fosite.NewDefaultJWKSFetcherStrategy(
			fosite.JWKSFetcherWithHTTPClient(rc),
		)
	}
}

// validateCredentialScopes returns an error naming the first requested
// credential scope an app may not ask for: one that is malformed, names every
// provider, asks to manage, narrows to a connection, or names a provider that
// is not requestable. Other scopes are not its concern.
func validateCredentialScopes(providers CredentialProviders, requested []string) error {
	for _, raw := range requested {
		if !strings.HasPrefix(raw, credentialScopePrefix) {
			continue
		}
		parsed, err := scope.Parse(raw, scopeStrategySelf)
		if err != nil {
			return fmt.Errorf("credential scope %q is not valid: %w", raw, err)
		}
		for _, p := range parsed {
			c, ok := p.(scope.Credential)
			if !ok || !c.Requestable() ||
				providers == nil || !providers.Requestable(credentials.ProviderID(c.Provider)) {
				return fmt.Errorf("credential scope %q may not be requested", raw)
			}
		}
	}
	return nil
}

// credentialProviders returns the providers a credential scope names, or none
// if raw is not a credential scope or does not parse.
func credentialProviders(raw string) []string {
	if !strings.HasPrefix(raw, credentialScopePrefix) {
		return nil
	}
	parsed, err := scope.Parse(raw, scopeStrategySelf)
	if err != nil {
		return nil
	}
	var providers []string
	for _, p := range parsed {
		if c, ok := p.(scope.Credential); ok && !slices.Contains(providers, string(c.Provider)) {
			providers = append(providers, string(c.Provider))
		}
	}
	return providers
}

// checkCredentialScopes is [validateCredentialScopes] for an authorization
// request, as the OAuth error to answer it with.
func (o *OAuthServer) checkCredentialScopes(requested []string) error {
	if err := validateCredentialScopes(o.credentialProviders, requested); err != nil {
		return fosite.ErrInvalidScope.WithHint(err.Error())
	}
	return nil
}
