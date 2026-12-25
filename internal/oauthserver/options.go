package oauthserver

import (
	"net/http"

	"github.com/hashicorp/go-retryablehttp"
	"github.com/ory/fosite"

	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/httpx"
)

// Option configures an [OAuthServer] beyond its required dependencies.
type Option func(*OAuthServer)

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
