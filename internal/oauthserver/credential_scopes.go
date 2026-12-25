package oauthserver

import (
	"net/http"

	"github.com/hashicorp/go-retryablehttp"
	"github.com/ory/fosite"

	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/httpx"
)

// Option configures an [OAuthServer] beyond its required dependencies.
type Option func(*OAuthServer)

// WithCredentialProviders sets the providers an app may request credential
// scopes for. Without it every credential scope is invalid.
func WithCredentialProviders(providers connections.Providers) Option {
	return func(o *OAuthServer) { o.credentialProviders = providers }
}

// WithCredentials sets the store consent lists an org's connections from.
// Without it consent builds no credential entries, so no credential scope is
// granted.
func WithCredentials(c connections.Store) Option {
	return func(o *OAuthServer) { o.credentials = c }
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

// checkCredentialScopes is [connections.Service.CheckRequested] for an
// authorization request, as the OAuth error to answer it with.
func (o *OAuthServer) checkCredentialScopes(requested []string) error {
	if err := o.connections.CheckRequested(requested); err != nil {
		return fosite.ErrInvalidScope.WithHint(err.Error())
	}
	return nil
}
