package oauthserver

import (
	"net/http"

	"github.com/habitat-network/habitat/internal/clientmetadata"
)

// Option configures an [OAuthServer] beyond its required dependencies.
type Option func(*OAuthServer)

// WithOutboundClient sets the client that apps' metadata and keys are fetched
// with. Apps choose those URLs, so c should only reach public addresses (see
// [httpx.NewPublicClient]). Without it any address can be reached.
func WithOutboundClient(c *http.Client) Option {
	return func(o *OAuthServer) {
		o.storage.clientMeta = clientmetadata.NewResolver(clientmetadata.WithClient(c))
		o.config.JWKSFetcherStrategy = newKeyFetcher(c)
	}
}
