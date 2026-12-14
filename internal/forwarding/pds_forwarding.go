package forwarding

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/authn/authnhttp"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pdsoauth"
)

// targetRoutedMethods maps XRPC method names that should be forwarded to the
// target's PDS (rather than the caller's) to the query param that identifies
// the target. These are all public, unauthenticated endpoints.
var targetRoutedMethods = map[string]string{
	"com.atproto.repo.getRecord":       "repo",
	"com.atproto.repo.listRecords":     "repo",
	"com.atproto.repo.describeRepo":    "repo",
	"com.atproto.sync.getRepo":         "did",
	"com.atproto.sync.getRecord":       "did",
	"com.atproto.sync.listBlobs":       "did",
	"com.atproto.sync.getLatestCommit": "did",
	"com.atproto.sync.getRepoStatus":   "did",
	"com.atproto.sync.getBlob":         "did",
}

// forwardedHeader marks a request this host forwarded to a target's PDS. Pear
// hosts no repos, so when a marked request arrives back here the target's PDS
// is this host (e.g. a did:web:*.test identity, which names pear as its PDS)
// and there is nothing to forward to: forwarding again would loop until the
// growing header list is refused.
const forwardedHeader = "X-Habitat-Pds-Forwarded"

type PDSForwarding struct {
	authn            *authn.Authenticator
	pdsClientFactory pdsoauth.HttpClientFactory
	dir              identity.Directory
	plainHTTPClient  *http.Client
}

var _ http.Handler = (*PDSForwarding)(nil)

// NewPDSForwarding forwards XRPC calls pear doesn't serve to a PDS.
// targetClient reaches the PDS of whichever repo an unauthenticated caller
// names, so it should refuse non-public addresses, as [httpx.NewPublicClient]
// does; redirects are refused whatever the client.
func NewPDSForwarding(
	authenticator *authn.Authenticator,
	pdsClientFactory pdsoauth.HttpClientFactory,
	dir identity.Directory,
	targetClient *http.Client,
) *PDSForwarding {
	return &PDSForwarding{
		authn:            authenticator,
		pdsClientFactory: pdsClientFactory,
		dir:              dir,
		plainHTTPClient:  withoutRedirects(targetClient),
	}
}

// ServeHTTP implements http.Handler.
func (p *PDSForwarding) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/xrpc/")
	if paramName, ok := targetRoutedMethods[method]; ok {
		target := r.URL.Query().Get(paramName)
		if target == "" {
			httpx.WriteInvalidRequest(
				r.Context(), w,
				"missing required query param: "+paramName,
				nil,
			)
			return
		}

		atid, err := syntax.ParseAtIdentifier(target)
		if err != nil {
			httpx.WriteInvalidRequest(r.Context(), w, "invalid "+paramName, err)
			return
		}

		p.serveTargetPDS(w, r, atid)
		return
	}
	p.serveCallerPDS(w, r)
}

// serveTargetPDS forwards a public read to the PDS of the repo it names. The
// caller is unauthenticated and chooses the repo, and so the host: nothing of
// the caller's but the allowlisted headers goes there.
func (p *PDSForwarding) serveTargetPDS(
	w http.ResponseWriter,
	r *http.Request,
	target syntax.AtIdentifier,
) {
	ctx := r.Context()
	if r.Header.Get(forwardedHeader) != "" {
		httpx.WriteRepoNotFound(ctx, w, fmt.Errorf("%s has no repo on this host", target))
		return
	}
	// Use context.Background() to avoid cached context cancelled errors: https://github.com/bluesky-social/indigo/pull/1345
	id, err := p.dir.Lookup(context.Background(), target)
	if err != nil {
		writeUpstreamUnreachable(ctx, w, "failed to look up target identity", err)
		return
	}

	pdsEndpoint, ok := id.Services["atproto_pds"]
	if !ok {
		writeUpstreamUnreachable(
			ctx, w, "target has no PDS service",
			fmt.Errorf("no atproto_pds service for %s", id.DID),
		)
		return
	}

	pdsURL, err := url.Parse(pdsEndpoint.URL)
	if err != nil {
		writeUpstreamUnreachable(ctx, w, "target has an invalid PDS URL", err)
		return
	}

	forward(
		w, r, pdsURL.ResolveReference(requestReference(r)), p.plainHTTPClient,
		func(h http.Header) { h.Set(forwardedHeader, "1") },
		upstreamIdleTimeout,
	)
}

// serveCallerPDS forwards an authenticated call to the caller's own PDS, with
// the PDS session pear holds for them.
func (p *PDSForwarding) serveCallerPDS(w http.ResponseWriter, r *http.Request) {
	caller, err := p.authn.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		authnhttp.WriteError(w, r, err)
		return
	}
	subject, ok := caller.Subject()
	if !ok {
		authnhttp.WriteError(w, r, authn.ErrNoCredential)
		return
	}

	dpopClient, err := p.pdsClientFactory.NewClient(r.Context(), subject)
	if err != nil {
		httpx.WriteServerError(r.Context(), w, fmt.Errorf("create PDS client: %w", err))
		return
	}

	// The client resolves the path against the caller's PDS and authorizes
	// the request itself.
	forward(w, r, requestReference(r), dpopClient, nil, upstreamIdleTimeout)
}

// requestReference is r's path and query, to resolve against an upstream host.
func requestReference(r *http.Request) *url.URL {
	return &url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
}
