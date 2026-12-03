package forwarding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/utils"
)

// protectedMethods are reserved for managing an account directly: never
// proxied, as in the reference PDS. Every com.atproto.admin.* method is too.
var protectedMethods = []string{
	"com.atproto.identity.requestPlcOperationSignature",
	"com.atproto.identity.signPlcOperation",
	"com.atproto.identity.updateHandle",
	"com.atproto.server.activateAccount",
	"com.atproto.server.confirmEmail",
	"com.atproto.server.createAppPassword",
	"com.atproto.server.deactivateAccount",
	"com.atproto.server.getAccountInviteCodes",
	"com.atproto.server.getSession",
	"com.atproto.server.listAppPasswords",
	"com.atproto.server.requestAccountDelete",
	"com.atproto.server.requestEmailConfirmation",
	"com.atproto.server.requestEmailUpdate",
	"com.atproto.server.revokeAppPassword",
	"com.atproto.server.updateEmail",
}

// sentOnHeaders are the request headers (besides x-atproto-* and, for a POST,
// content-type and content-encoding) passed on to the service.
var sentOnHeaders = []string{"Accept-Language", "Atproto-Accept-Labelers", "X-Bsky-Topics"}

// passedBackHeaders are the response headers passed back besides content-*.
var passedBackHeaders = []string{"Atproto-Repo-Rev", "Atproto-Content-Labelers", "Retry-After"}

// failureNames are XRPC's names for a failure status where the service names none.
var failureNames = map[int]string{
	400: "InvalidRequest",
	401: "AuthenticationRequired",
	403: "Forbidden",
	404: "XRPCNotSupported",
	406: "NotAcceptable",
	413: "PayloadTooLarge",
	415: "UnsupportedMediaType",
	429: "RateLimitExceeded",
	500: "InternalServerError",
	501: "MethodNotImplemented",
	502: "UpstreamFailure",
	503: "NotEnoughResources",
	504: "UpstreamTimeout",
}

// failureAtMost caps the bytes of a service's failure read for its error name.
const failureAtMost = 64 * 1024

func isProtectedMethod(nsid string) bool {
	lower := strings.ToLower(nsid)
	if strings.HasPrefix(lower, "com.atproto.admin.") {
		return true
	}
	for _, p := range protectedMethods {
		if strings.EqualFold(p, lower) {
			return true
		}
	}
	return false
}

// parseProxyHeader splits "did#service", refusing the shapes the reference PDS refuses.
func parseProxyHeader(header string) (did, service string, err error) {
	did, service, ok := strings.Cut(header, "#")
	switch {
	case !ok:
		return "", "", errors.New("no service id specified in proxy header")
	case did == "":
		return "", "", errors.New("no did specified in proxy header")
	case service == "":
		return "", "", errors.New("no service id specified in proxy header")
	case strings.Contains(service, "#"):
		return "", "", errors.New("invalid proxy header format")
	case strings.Contains(header, " "):
		return "", "", errors.New("proxy header cannot contain spaces")
	}
	return did, service, nil
}

// ServiceProxy implements AT Protocol service proxying: when an incoming XRPC
// request carries an Atproto-Proxy header, it validates the caller's OAuth
// session and forwards the request to the specified service using a service
// auth JWT signed on the caller's behalf.
type serviceProxy struct {
	validator        authn.RequestValidator
	hive             hive.Hive
	dir              identity.Directory
	httpClient       *http.Client
	pdsClientFactory pdsoauth.HttpClientFactory
}

// NewServiceProxy constructs a ServiceProxy, which is a MiddlewareFunc and intercepts requests that have atproto-proxy in the headers.
// validator validates the incoming caller's session.
// hive signs service auth JWTs for forwarded requests via hive.SignServiceAuth.
// dir resolves external DIDs to find service endpoints.
func NewServiceProxy(
	validator authn.RequestValidator,
	hive hive.Hive,
	dir identity.Directory,
	clientFactory pdsoauth.HttpClientFactory,
) func(http.Handler) http.Handler /* type of mux.MiddlewareFunc */ {
	sp := &serviceProxy{
		validator:        validator,
		hive:             hive,
		dir:              dir,
		httpClient:       httpx.NewClient(),
		pdsClientFactory: clientFactory,
	}

	// Requests carrying an Atproto-Proxy header on an XRPC path are intercepted and
	// forwarded to the specified service; all other requests pass through unchanged.
	middleware := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyHeader := r.Header.Get("Atproto-Proxy")
			if proxyHeader == "" || !strings.HasPrefix(r.URL.Path, "/xrpc/") {
				next.ServeHTTP(w, r)
				return
			}
			sp.proxy(w, r, proxyHeader)
		})
	}
	return middleware
}

func (s *serviceProxy) proxy(w http.ResponseWriter, r *http.Request, proxyHeader string) {
	ctx := r.Context()
	if isProtectedMethod(strings.TrimPrefix(r.URL.Path, "/xrpc/")) {
		httpx.WriteError(ctx, w, "InvalidToken", "Bad token method", http.StatusBadRequest)
		return
	}
	// Validate the caller's OAuth session before acting on their behalf.
	credInfo, ok := s.validator.Request(
		authn.WithMethods(authn.ValidatorMethodOAuth),
	).Validate(w, r)
	if !ok {
		return
	}

	rawDID, serviceID, err := parseProxyHeader(proxyHeader)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return
	}

	targetDID, ok := httpx.ParseDIDInput(ctx, w, rawDID, "service did")
	if !ok {
		return
	}

	// Use context.Background() to avoid cached context cancelled errors:
	// https://github.com/bluesky-social/indigo/pull/1345
	id, err := s.dir.LookupDID(context.Background(), targetDID)
	if err != nil {
		utils.LogAndHTTPError(
			ctx,
			w,
			err,
			"[service proxy]: failed to resolve proxy target DID",
			http.StatusBadGateway,
		)
		return
	}

	svc, ok := id.Services[serviceID]
	if !ok {
		utils.WriteHTTPError(
			w,
			fmt.Errorf("service %q not found in DID document for %s", serviceID, targetDID),
			http.StatusBadRequest,
		)
		return
	}

	nsid, ok := httpx.ParseNSIDInput(ctx, w, strings.TrimPrefix(r.URL.Path, "/xrpc/"), "nsid")
	if !ok {
		return
	}

	// Habitat owns user signing keys, so it signs service auth tokens on behalf
	// of users — the same role a PDS fills when calling com.atproto.server.getServiceAuth.
	var token string
	privKey, err := s.hive.PrivateKeyForDID(ctx, credInfo.Subject)
	if errors.Is(err, identity.ErrDIDNotFound) {
		token, err = s.fetchRemoteServiceAuth(ctx, credInfo, proxyHeader, nsid)
		if err != nil {
			httpx.WriteServerError(ctx, w,
				fmt.Errorf("failed to fetch remote service auth: %w", err))
			return
		}
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to sign service auth: %w", err))
		return
	} else {
		token, err = utils.ServiceAuthToken(
			privKey, credInfo.Subject, targetDID.String()+"#"+serviceID, &nsid, nil,
		)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to sign service auth: %w", err))
			return
		}
	}

	base, err := url.Parse(svc.URL)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid service URL in aud DID document", err)
		return
	}
	forwardURL := base.ResolveReference(r.URL)

	var body io.Reader
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		body = r.Body
	}

	outReq, err := http.NewRequestWithContext(ctx, r.Method, forwardURL.String(), body)
	if err != nil {
		utils.LogAndHTTPError(
			ctx,
			w,
			err,
			"[service proxy]: failed to build forwarded request",
			http.StatusInternalServerError,
		)
		return
	}

	copyAllowedRequestHeaders(outReq.Header, r)
	outReq.Header.Set("Authorization", "Bearer "+token)

	resp, err := s.httpClient.Do(outReq)
	if err != nil {
		utils.LogAndHTTPError(
			ctx,
			w,
			err,
			"[service proxy]: forwarded request failed",
			http.StatusBadGateway,
		)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= http.StatusBadRequest {
		writeUpstreamFailure(ctx, w, resp)
		return
	}
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		if utils.ShouldLog(err) {
			slog.ErrorContext(
				ctx,
				"[service proxy]: failed to copy response body",
				"err",
				err,
			)
		}
	}
}

// copyAllowedRequestHeaders sends on only what the reference PDS does; notably
// never cookies, DPoP, Atproto-Proxy or Habitat-Auth-Method.
func copyAllowedRequestHeaders(dst http.Header, r *http.Request) {
	if ae := r.Header.Get("Accept-Encoding"); ae != "" {
		dst.Set("Accept-Encoding", ae)
	} else {
		dst.Set("Accept-Encoding", "identity")
	}
	names := slices.Clone(sentOnHeaders)
	if r.Method == http.MethodPost {
		names = append(names, "Content-Type", "Content-Encoding")
	}
	for _, name := range names {
		if v := r.Header.Get(name); v != "" {
			dst.Set(name, v)
		}
	}
	for name, values := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-atproto-") {
			dst[name] = slices.Clone(values)
		}
	}
}

// copyResponseHeaders passes back the named headers and, for a success, the
// content-* ones. Access-Control-* and Vary are not among them: when the target
// is this same pear instance its CORS middleware already ran, and duplicates
// make browsers fail the request.
func copyResponseHeaders(dst, src http.Header) {
	for _, name := range passedBackHeaders {
		for _, v := range src.Values(name) {
			dst.Add(name, v)
		}
	}
	for name, values := range src {
		if strings.HasPrefix(strings.ToLower(name), "content-") {
			for _, v := range values {
				dst.Add(name, v)
			}
		}
	}
}

// writeUpstreamFailure answers with the service's error name and message when
// its body is JSON, else the status's XRPC name; a 500 is reported as 502.
func writeUpstreamFailure(ctx context.Context, w http.ResponseWriter, resp *http.Response) {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, failureAtMost))
	var said struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &said)
	name := said.Error
	if name == "" {
		name = failureNames[resp.StatusCode]
	}
	if name == "" {
		name = "Unknown"
	}
	message := said.Message
	if message == "" {
		message = name
	}
	status := resp.StatusCode
	if status == http.StatusInternalServerError {
		status = http.StatusBadGateway
	}
	for _, n := range passedBackHeaders {
		for _, v := range resp.Header.Values(n) {
			w.Header().Add(n, v)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{
		"error": name, "message": message,
	}); err != nil {
		slog.ErrorContext(ctx, "[service proxy]: failed to write failure", "err", err)
	}
}

func (s *serviceProxy) fetchRemoteServiceAuth(
	ctx context.Context,
	credInfo *authn.CredentialInfo,
	proxyHeader string, nsid syntax.NSID,
) (string, error) {
	slog.WarnContext(ctx, "fetching remove service auth", "proxy", proxyHeader, "nsid", nsid)
	pdsClient, err := s.pdsClientFactory.NewClient(ctx, credInfo.Subject)
	if err != nil {
		return "", fmt.Errorf("failed to create PDS client: %w", err)
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		"/xrpc/com.atproto.server.getServiceAuth?"+url.Values{
			"aud": {proxyHeader},
			"lxm": {nsid.String()},
		}.Encode(),
		http.NoBody,
	)
	slog.WarnContext(ctx, "fetching remove service auth", "req", req.URL.String())
	if err != nil {
		return "", fmt.Errorf("failed to build service auth request: %w", err)
	}
	resp, err := pdsClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to get service auth: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var serviceAuth struct {
		Token   string
		Error   string
		Message string
	}
	if err := json.NewDecoder(resp.Body).Decode(&serviceAuth); err != nil {
		return "", fmt.Errorf("failed to decode service auth: %w", err)
	}
	if serviceAuth.Token == "" {
		return "", fmt.Errorf(
			"failed to fetch remove service auth: %s %s",
			serviceAuth.Error,
			serviceAuth.Message,
		)
	}
	slog.WarnContext(ctx, "fetched remove service auth", "token", serviceAuth.Token)
	return serviceAuth.Token, nil
}
