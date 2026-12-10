package identity

import (
	"net/http"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/utils"
)

type directoryOptions struct {
	plcURL     string
	httpClient *http.Client
}

// WithPLCURL resolves did:plc DIDs against plcURL instead of the public
// plc.directory. Test beds point it at a local PLC server. An empty URL keeps
// the default.
func WithPLCURL(plcURL string) utils.Opt[directoryOptions] {
	return func(o *directoryOptions) {
		if plcURL != "" {
			o.plcURL = plcURL
		}
	}
}

// WithHTTPClient makes the directory use c for did:web and handle resolution.
// Pass pear's outbound client so the directory follows the same
// public/private network policy as every other host a caller or org admin
// names.
func WithHTTPClient(c *http.Client) utils.Opt[directoryOptions] {
	return func(o *directoryOptions) {
		if c != nil {
			o.httpClient = c
		}
	}
}

// NewDirectory returns the default atproto identity directory.
func NewDirectory(opts ...utils.Opt[directoryOptions]) identity.Directory {
	o := utils.ResolveOptions(directoryOptions{
		plcURL:     identity.DefaultPLCURL,
		httpClient: httpx.NewPublicClient(),
	}, opts)
	base := identity.BaseDirectory{
		PLCURL:     o.plcURL,
		HTTPClient: *o.httpClient,
		// The PLC directory is operator-configured, not chosen by a caller, so
		// it is trusted: reach it with a plain client like indigo's default
		// directory does, whatever the outbound network policy is.
		PLCClient:           &http.Client{Timeout: 10 * time.Second},
		TryAuthoritativeDNS: true,
	}
	if o.plcURL != identity.DefaultPLCURL {
		// Short TTLs: a test bed creates identities and then resolves them at once.
		return identity.NewCacheDirectory(&base, 10_000, time.Minute, 2*time.Second, 2*time.Second)
	}
	return identity.NewCacheDirectory(&base, 250_000, time.Hour*24, time.Minute*2, time.Minute*5)
}
