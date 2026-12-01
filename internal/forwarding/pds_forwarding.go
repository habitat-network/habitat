package forwarding

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/utils"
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
	validator        authn.RequestValidator
	pdsClientFactory pdsoauth.HttpClientFactory
	dir              identity.Directory
	plainHTTPClient  *http.Client
}

var _ http.Handler = (*PDSForwarding)(nil)

func NewPDSForwarding(
	validator authn.RequestValidator,
	pdsClientFactory pdsoauth.HttpClientFactory,
	dir identity.Directory,
) *PDSForwarding {
	return &PDSForwarding{
		validator:        validator,
		pdsClientFactory: pdsClientFactory,
		dir:              dir,
		plainHTTPClient:  httpx.NewClient(),
	}
}

// ServeHTTP implements http.Handler.
func (p *PDSForwarding) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/xrpc/")
	if paramName, ok := targetRoutedMethods[method]; ok {
		target := r.URL.Query().Get(paramName)
		if target == "" {
			utils.LogAndHTTPError(
				r.Context(), w,
				fmt.Errorf("missing required query param: %s", paramName),
				"[pds forwarding]: missing target param",
				http.StatusBadRequest,
			)
			return
		}

		atid, err := syntax.ParseAtIdentifier(target)
		if err != nil {
			utils.LogAndHTTPError(
				r.Context(),
				w,
				err,
				"[pds forwarding]: invalid target identifier",
				http.StatusBadRequest,
			)
			return
		}

		p.serveTargetPDS(w, r, atid)
		return
	}
	p.serveCallerPDS(w, r)
}

func (p *PDSForwarding) serveTargetPDS(
	w http.ResponseWriter,
	r *http.Request,
	caller syntax.AtIdentifier,
) {
	if r.Header.Get(forwardedHeader) != "" {
		httpx.WriteRepoNotFound(
			r.Context(), w,
			fmt.Errorf("%s has no repo on this host", caller),
		)
		return
	}
	// Use context.Background() to avoid cached context cancelled errors: https://github.com/bluesky-social/indigo/pull/1345
	id, err := p.dir.Lookup(context.Background(), caller)
	if err != nil {
		utils.LogAndHTTPError(
			r.Context(),
			w,
			err,
			"[pds forwarding]: failed to lookup target identity",
			http.StatusBadGateway,
		)
		return
	}

	pdsEndpoint, ok := id.Services["atproto_pds"]
	if !ok {
		utils.LogAndHTTPError(
			r.Context(), w,
			fmt.Errorf("no atproto_pds service for %s", id.DID),
			"[pds forwarding]: target has no PDS service",
			http.StatusBadGateway,
		)
		return
	}

	pdsURL, err := url.Parse(pdsEndpoint.URL)
	if err != nil {
		utils.LogAndHTTPError(
			r.Context(),
			w,
			err,
			"[pds forwarding]: failed to parse target PDS URL",
			http.StatusInternalServerError,
		)
		return
	}

	requestURI, err := url.Parse(r.URL.RequestURI())
	if err != nil {
		utils.LogAndHTTPError(
			r.Context(),
			w,
			err,
			"[pds forwarding]: failed to parse request URI",
			http.StatusInternalServerError,
		)
		return
	}
	targetURL := pdsURL.ResolveReference(requestURI)

	var body io.Reader
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		body = r.Body
	}

	req, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), body)
	if err != nil {
		utils.LogAndHTTPError(
			r.Context(),
			w,
			err,
			"[pds forwarding]: failed to create forwarding request",
			http.StatusInternalServerError,
		)
		return
	}

	req.Header = r.Header.Clone()
	for _, h := range strings.Split(req.Header.Get("Connection"), ",") {
		req.Header.Del(strings.TrimSpace(h))
	}
	req.Header.Del("Connection")
	req.Header.Del("Upgrade")
	req.Header.Del("Keep-Alive")
	req.Header.Del("Transfer-Encoding")
	req.Header.Del("Te")
	// Strip auth headers — these are public endpoints and forwarding them to a
	// third-party PDS would be a security issue.
	req.Header.Del("Authorization")
	req.Header.Del("DPoP")
	req.Header.Set(forwardedHeader, "1")

	resp, err := p.plainHTTPClient.Do(req)
	if err != nil {
		utils.LogAndHTTPError(
			r.Context(),
			w,
			err,
			"[pds forwarding]: failed to forward request to target PDS",
			http.StatusBadGateway,
		)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	for key, values := range resp.Header {
		for _, value := range values {
			w.Header().Set(key, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		if utils.ShouldLog(err) {
			slog.ErrorContext(
				r.Context(),
				"[pds forwarding]: failed to copy response body",
				"err",
				err,
			)
		}
	}
}

func (p *PDSForwarding) serveCallerPDS(w http.ResponseWriter, r *http.Request) {
	credInfo, ok := p.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth),
	).Validate(w, r)
	if !ok {
		return
	}
	// Only pass body for methods that support it
	var body io.Reader
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		body = r.Body
	}

	req, err := http.NewRequestWithContext(r.Context(), r.Method, r.URL.RequestURI(), body)
	if err != nil {
		utils.LogAndHTTPError(
			r.Context(),
			w,
			err,
			"[pds forwarding]: failed to create forwarding request",
			http.StatusInternalServerError,
		)
		return
	}
	// Copy headers from original request, stripping hop-by-hop headers that
	// must not be forwarded (e.g. Connection: upgrade, which HTTP/2 rejects).
	req.Header = r.Header.Clone()
	for _, h := range strings.Split(req.Header.Get("Connection"), ",") {
		req.Header.Del(strings.TrimSpace(h))
	}
	req.Header.Del("Connection")
	req.Header.Del("Upgrade")
	req.Header.Del("Keep-Alive")
	req.Header.Del("Transfer-Encoding")
	req.Header.Del("Te")

	dpopClient, err := p.pdsClientFactory.NewClient(r.Context(), credInfo.Subject)
	if err != nil {
		utils.LogAndHTTPError(
			r.Context(),
			w,
			err,
			"[pds forwarding]: failed to create dpop client",
			http.StatusInternalServerError,
		)

		return
	}

	// Forward the request using the dpopClient
	resp, err := dpopClient.Do(req)
	if err != nil {
		// dpopClient.Do only returns an error for transport-level failures (network
		// errors, signing errors, etc.) — never for PDS auth failures, which come
		// back as valid HTTP responses. So always return 502 here.
		utils.LogAndHTTPError(
			r.Context(),
			w,
			err,
			"[pds forwarding]: failed to forward request",
			http.StatusBadGateway,
		)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	// Copy response headers
	for key, values := range resp.Header {
		for _, value := range values {
			w.Header().Set(key, value)
		}
	}
	// Set the status code
	w.WriteHeader(resp.StatusCode)
	// Copy response body
	if _, err := io.Copy(w, resp.Body); err != nil {
		// Log error but can't change status code at this point
		if utils.ShouldLog(err) {
			slog.ErrorContext(
				r.Context(),
				"[pds forwarding]: failed to copy response body",
				"err",
				err,
			)
		}
		return
	}
}
