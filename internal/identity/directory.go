package identity

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
)

// NewDirectory returns a cached atproto identity directory that makes its
// did:web, did:plc and handle requests with client, so the caller decides
// which addresses they may reach (indigo's DefaultDirectory only reaches
// public ones). did:plc DIDs resolve against plcURL, or the public
// plc.directory when it is empty.
//
// A process should build one and share it, so every lookup shares its cache.
func NewDirectory(plcURL string, client *http.Client) identity.Directory {
	httpClient := *client
	httpClient.Timeout = 10 * time.Second
	base := identity.BaseDirectory{
		PLCURL:     identity.DefaultPLCURL,
		HTTPClient: httpClient,
		Resolver: net.Resolver{
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				d := net.Dialer{Timeout: 3 * time.Second}
				return d.DialContext(ctx, network, address)
			},
		},
		TryAuthoritativeDNS: true,
		// The main Bluesky PDS only supports HTTP handle resolution.
		SkipDNSDomainSuffixes: []string{".bsky.social"},
	}
	if plcURL == "" {
		// The same cache as indigo's DefaultDirectory.
		return identity.NewCacheDirectory(
			&base, 250_000, 24*time.Hour, 2*time.Minute, 5*time.Minute,
		)
	}
	base.PLCURL = plcURL
	// Short TTLs: a test bed with its own PLC creates identities and then
	// resolves them at once.
	return identity.NewCacheDirectory(&base, 10_000, time.Minute, 2*time.Second, 2*time.Second)
}
