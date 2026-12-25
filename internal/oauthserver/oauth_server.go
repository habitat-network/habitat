// Package oauthserver is the protocol half of pear's OAuth server: the endpoints
// programs call, the clients and requests it accepts, and the codes and tokens
// it issues. It knows nothing of browsers. Package authorize takes a person
// through a request, between [OAuthServer.OpenRequest] and
// [OAuthServer.Approve] or [OAuthServer.Refuse].
package oauthserver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/signedtoken"
	"github.com/ory/fosite"
	"github.com/ory/fosite/compose"
	"github.com/ory/fosite/handler/oauth2"
	"github.com/ory/fosite/token/hmac"
	"go.opentelemetry.io/otel/metric"
	"gorm.io/gorm"
)

const accessTokenLifetime = 15 * time.Minute

// OAuthServer implements an OAuth 2.0 authorization server with AT Protocol integration.
// It handles OAuth authorization flows, token issuance, and integrates with DPoP
// for proof-of-possession token binding.
type OAuthServer struct {
	// Metrics
	metrics *metrics

	provider fosite.OAuth2Provider
	// config is the provider's configuration, which Refuse reads as fosite's own
	// error writer does.
	config    *fosite.Config
	directory identity.Directory // AT Protocol identity directory for handle resolution
	storage   *store

	// issuer origin (https URL, no path) the discovery metadata is built from.
	issuer string

	// hooks is what the endpoints programs call ask of the rest of pear.
	hooks Hooks
}

// NewOAuthServer creates a new OAuth 2.0 authorization server instance.
//
// The server is configured with:
//   - Authorization Code Grant with PKCE
//   - Refresh Token Grant
//   - JWT Bearer Grant (RFC 7523) for a hardcoded allow-list of clients
//   - JWT token strategy for access tokens
//   - Integration with AT Protocol identity directory
//   - Database storage for OAuth sessions and PDS tokens
//
// Parameters:
//   - directory: AT Protocol identity directory for resolving handles to DIDs
//   - db: GORM database connection for storing OAuth sessions
//   - kv: short-lived OAuth state (requests, authorization codes and refresh
//     tokens); the caller passes a store already namespaced for this server
//   - issuer: this server's issuer origin (an https URL with no path), from
//     which the endpoint URLs in the discovery metadata and the token endpoint
//     URL (used to validate the "aud" claim of JWT Bearer assertions) are built
//   - hooks: what the server asks of the rest of pear
//   - opts: optional settings, such as [WithOutboundClient]
//
// Returns a configured OAuthServer ready to handle authorization requests.
func NewOAuthServer(
	secret []byte,
	directory identity.Directory,
	db *gorm.DB,
	kv keyval.Store,
	meter metric.Meter,
	issuer string,
	approvedJwtBearerClients ApprovedClientStore,
	hooks Hooks,
	opts ...Option,
) (*OAuthServer, error) {
	mcpResource := issuer + MCPResourcePath
	config := &fosite.Config{
		GlobalSecret:        secret,
		AccessTokenLifespan: accessTokenLifetime,
		RefreshTokenScopes:  []string{},
		ScopeStrategy:       scopeStrategy,
		TokenURL:            issuer,
		// Without it fosite refuses every refresh of a token with an audience.
		AudienceMatchingStrategy: audienceStrategy(mcpResource),
		// The JWT Bearer grant identifies the client solely via the "iss"
		// claim of the assertion (checked against jwtBearerAllowedClients),
		// so a separate client_id/secret on the token request isn't required.
		GrantTypeJWTBearerCanSkipClientAuth: true,
		// Every client this server issues tokens to is public (atproto
		// client-id metadata clients and RFC 7591-registered MCP clients
		// alike), so PKCE is mandatory across both endpoint sets.
		EnforcePKCE:                 true,
		EnforcePKCEForPublicClients: true,
		// What a code's request keeps of its form when it is stored. The
		// redirect URI is in the session.
		SanitationWhiteList: []string{"code_challenge", "code_challenge_method"},
	}

	privateKey, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), secret)
	if err != nil {
		return nil, fmt.Errorf("failed to parse private key: %w", err)
	}
	strategy := compose.NewOAuth2JWTStrategy(func(ctx context.Context) (any, error) {
		return privateKey, nil
	}, oauth2.NewHMACSHAStrategy(&hmac.HMACStrategy{Config: config}, config), config)
	storage, err := newStore(
		db, approvedJwtBearerClients, clientmetadata.NewResolver(), kv, config,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create storage: %w", err)
	}
	storage.mcpResource = mcpResource

	oauthMetrics, err := newMetrics(meter)
	if err != nil {
		return nil, err
	}

	o := &OAuthServer{
		metrics: oauthMetrics,
		provider: compose.Compose(
			config,
			storage,
			strategy,
			compose.OAuth2AuthorizeExplicitFactory,
			compose.OAuth2RefreshTokenGrantFactory,
			compose.OAuth2PKCEFactory,
			compose.OAuth2StatelessJWTIntrospectionFactory, // Use stateless JWT introspection
			compose.RFC7523AssertionGrantFactory,
			compose.PushedAuthorizeHandlerFactory,
		),
		config:    config,
		directory: directory,
		storage:   storage,
		issuer:    issuer,
		hooks:     hooks,
	}
	config.ClientAuthenticationStrategy = o.authenticateClient
	for _, opt := range opts {
		opt(o)
	}
	if config.JWKSFetcherStrategy == nil {
		// fosite's own would take keys of any size.
		config.JWKSFetcherStrategy = newKeyFetcher(httpx.NewClient())
	}
	return o, nil
}

// HandlePAR processes RFC 9126 Pushed Authorization Requests. The client POSTs
// the authorization request parameters (form-encoded, or JSON — see
// parRequestBody) and receives a
// request_uri it can then hand to the authorization endpoint. PAR is supported
// but not required, so clients may also call /oauth/authorize directly.
func (o *OAuthServer) HandlePAR(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if hasJSONBody(r) {
		var body parRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			httpx.WriteInvalidRequest(ctx, w, "failed to decode json request body", err)
			return
		}
		// fosite's PAR handler reads r.Form. Setting it also makes the
		// ParseMultipartForm call in there skip parsing the JSON body.
		r.Form = body.formValues()
	}
	if err := parseForm(r); err != nil {
		logError(ctx, err)
		o.provider.WritePushedAuthorizeError(ctx, w, nil, err)
		return
	}
	o.normalizeLoopbackRedirect(ctx, r.Form)
	// Checked now, while the client can still be told. Who it names is worked out
	// when the request is opened.
	if err := o.hooks.CheckHint(ctx, r.FormValue("login_hint")); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to resolve login hint", err)
		return
	}
	if err := checkToken(r.FormValue("request"), fosite.ErrInvalidRequestObject); err != nil {
		logError(ctx, err)
		o.provider.WritePushedAuthorizeError(ctx, w, nil, err)
		return
	}
	req, err := o.provider.NewPushedAuthorizeRequest(ctx, r)
	if err != nil {
		if errors.Is(err, errNotClaimed) {
			// fosite blames the client for whatever goes wrong here.
			err = notClaimed(err)
		}
		logError(ctx, err)
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	if err := checkClientMetadata(req.GetClient()); err != nil {
		err := fosite.ErrInvalidClient.WithHint(err.Error())
		logError(ctx, err, "client_id", req.GetClient().GetID())
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	if IsRefusedRedirect(req.GetRedirectURI().String()) {
		err := fosite.ErrInvalidRequest.WithHint(
			"The redirect URI must lead to another site, or to an app.",
		)
		logError(ctx, err, "client_id", req.GetClient().GetID())
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	if err := o.checkScopes(req.GetRequestedScopes()); err != nil {
		logError(ctx, err)
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	resp, err := o.provider.NewPushedAuthorizeResponse(ctx, req, newSession())
	if err != nil {
		logError(ctx, err)
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	o.provider.WritePushedAuthorizeResponse(ctx, w, req, resp)
}

// HandleToken processes OAuth 2.0 token requests from the client.
//
// This handler supports the following grant types:
//   - authorization_code: Exchange an authorization code for access and refresh tokens
//   - refresh_token: Use a refresh token to obtain a new access token
//   - urn:ietf:params:oauth:grant-type:jwt-bearer: Exchange a signed JWT assertion,
//     from a hardcoded allow-list of clients, for an access token
//
// The handler:
//  1. Validates the client's token request (client credentials, grant type, etc.)
//  2. Generates new access and refresh tokens
//  3. Returns the token response in JSON format
//
// Token requests must be POST requests with application/x-www-form-urlencoded content type
// and include the appropriate grant_type and credentials.
//
// Errors are written directly to the response using the OAuth error format.
func (o *OAuthServer) HandleToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	ctx := r.Context()
	if hasJSONBody(r) {
		var body tokenRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			httpx.WriteInvalidRequest(ctx, w, "failed to decode json request body", err)
			return
		}
		// fosite's token handler reads r.PostForm. Setting it also makes the
		// ParseMultipartForm call in there skip parsing the JSON body.
		r.PostForm = body.formValues()
	}
	if err := parseForm(r); err != nil {
		logError(ctx, err)
		o.provider.WriteAccessError(ctx, w, nil, err)
		return
	}
	clientAssertion := takeClientAssertion(r)
	if isJWTBearer(r.PostForm) {
		if err := checkToken(r.PostForm.Get("assertion"), fosite.ErrInvalidGrant); err != nil {
			logError(ctx, err)
			o.provider.WriteAccessError(ctx, w, nil, err)
			return
		}
	}
	req, err := o.provider.NewAccessRequest(ctx, r, newSession())
	if err != nil {
		err = correctReuseError(err)
		logError(ctx, err)
		o.provider.WriteAccessError(ctx, w, req, err)
		return
	}
	if req.GetGrantTypes().ExactOne("refresh_token") {
		o.metrics.refreshTokenRequestCtr.Add(ctx, 1)
	}
	// Before NewAccessResponse uses up the code or refresh token.
	if req.GetGrantTypes().ExactOne(grantJWTBearer) {
		err = o.claimBearer(ctx, r, req, clientAssertion)
	} else if err = checkRedirectURI(req); err == nil {
		err = checkClientKey(req)
	}
	if err != nil {
		logError(ctx, err)
		o.provider.WriteAccessError(ctx, w, req, err)
		return
	}
	resp, err := o.provider.NewAccessResponse(ctx, req)
	if err != nil {
		err = correctReuseError(err)
		logError(ctx, err)
		o.provider.WriteAccessError(ctx, w, req, err)
		return
	}
	if req.GetGrantTypes().ExactOne("authorization_code") {
		if err := o.hooks.CodeExchanged(
			ctx,
			syntax.DID(req.GetSession().GetSubject()),
			req.GetClient().GetID(),
			req.GetGrantedScopes(),
		); err != nil {
			logError(ctx, err)
			httpx.WriteServerError(ctx, w, err)
			return
		}
	}
	resp.SetExtra("sub", req.GetSession().GetSubject())
	// The atproto OAuth client requires DPoP-bound tokens and rejects any
	// token_type other than "DPoP"; MCP clients expect plain bearer tokens.
	// Habitat does not yet enforce DPoP server-side (tokens remain bearer
	// tokens in practice either way), but we advertise the type clients of each
	// door expect. A service that came with its own assertion used neither, and
	// expects DPoP (see pkg/oauthclient).
	// TODO: implement real DPoP proof validation and key binding.
	tokenType := "DPoP"
	if sessionOf(req).Door == MCP {
		tokenType = "Bearer"
	}
	resp.SetTokenType(tokenType)
	o.provider.WriteAccessResponse(ctx, w, req, resp)
}

// correctReuseError is err, except where fosite blames the wrong side for what
// happened to a used code.
func correctReuseError(err error) error {
	if errors.Is(err, fosite.ErrInvalidatedAuthorizeCode) {
		// Another request used the code after this one read it, which fosite
		// takes for a fault of the store.
		return fosite.ErrInvalidGrant.WithWrap(err).
			WithHint("The authorization code has already been used.")
	}
	// When a used code's session can't be revoked, fosite still answers that the
	// code is wrong. It keeps nothing of the cause but its text.
	if rfcErr, ok := errors.AsType[*fosite.RFC6749Error](err); ok &&
		strings.Contains(rfcErr.DebugField, errNotRevoked.Error()) {
		return fosite.ErrServerError.WithWrap(err).WithDebug(rfcErr.DebugField)
	}
	return err
}

// logError logs why a token or authorize request was refused, with the debug
// text that clients aren't sent. fosite may answer with an error of its own around
// the one that says why, so the innermost is logged too. args are further slog
// attributes.
func logError(ctx context.Context, err error, args ...any) {
	args = append(args, "err", err)
	if rfcErr, ok := errors.AsType[*fosite.RFC6749Error](err); ok {
		args = append(args,
			"error_field", rfcErr.ErrorField,
			"hint", rfcErr.HintField,
			"debug", rfcErr.DebugField,
		)
		cause := rfcErr
		for {
			next, ok := errors.AsType[*fosite.RFC6749Error](cause.Cause())
			if !ok {
				break
			}
			cause = next
		}
		if cause.HintField != "" && cause.HintField != rfcErr.HintField {
			args = append(args, "cause_hint", cause.HintField)
		}
		if cause.DebugField != "" && cause.DebugField != rfcErr.DebugField {
			args = append(args, "cause_debug", cause.DebugField)
		}
	}
	slog.ErrorContext(ctx, "oauth request error", args...)
}

var _ authn.Verifier = (*OAuthServer)(nil)

func (o *OAuthServer) CanHandle(r *http.Request) bool {
	token, err := signedtoken.Parse(tokenFromRequest(r))
	if err == nil && token.Headers[0].ExtraHeaders["typ"] == "oauth+JWT" {
		return true
	}
	return r.Header.Get("Habitat-Auth-Method") == "oauth"
}

// Validate validates the request's access token and writes an error response
// to w if validation fails. It serves the OAuth server's own endpoints; XRPC
// handlers authenticate through [OAuthServer.Authenticate].
func (o *OAuthServer) Validate(
	w http.ResponseWriter,
	r *http.Request,
) (*authn.CredentialInfo, bool) {
	ctx := r.Context()
	token := tokenFromRequest(r)
	credInfo, ok, err := o.ValidateRaw(ctx, token)
	if err != nil || !ok {
		// TODO: we should delegate the response to o.provider.WriteIntrospectionError(ctx, err)
		// Unfortunately that was returning a 200 http response, so we write our own error here.
		slog.WarnContext(ctx, "invalid token", "err", err)
		// RFC 6750's error="invalid_token" covers expired, revoked, or otherwise
		// invalid tokens. Client libraries (e.g. indigo's oauth.ClientSession)
		// key off this exact header to know to refresh and retry rather than
		// surfacing a hard failure.
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		httpx.WriteError(ctx, w, "Unauthorized", "", http.StatusUnauthorized)
		return nil, false
	}

	return credInfo, true
}

// Authenticate implements [authn.Verifier]: it verifies the request's access
// token and names who it identifies, a person's own session or a group's
// session with the member who authorized it. It writes no response.
func (o *OAuthServer) Authenticate(r *http.Request) (authn.Caller, error) {
	return o.VerifyToken(r.Context(), tokenFromRequest(r))
}

// VerifyToken verifies an access token presented outside an XRPC request,
// as the MCP endpoint's bearer tokens are, and names who it identifies as
// [OAuthServer.Authenticate] does.
func (o *OAuthServer) VerifyToken(ctx context.Context, token string) (authn.Caller, error) {
	cred, _, err := o.ValidateRaw(ctx, token)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", authn.ErrInvalidToken, err)
	}
	if cred.Authorizer != "" {
		return authn.GroupSession{
			Group:      cred.Subject,
			Authorizer: cred.Authorizer,
			Scopes:     scope.Granted(cred.Scopes, cred.Subject),
		}, nil
	}
	return authn.Account{
		DID:    cred.Subject,
		Scopes: scope.Granted(cred.Scopes, cred.Subject),
	}, nil
}

func tokenFromRequest(r *http.Request) string {
	// The token may arrive under the Bearer or (from atproto clients) the DPoP
	// auth scheme. Strip either prefix before parsing, and fall back to the
	// Habitat-Auth-Method header if the token isn't a parseable oauth+JWT.
	tokenStr := r.Header.Get("Authorization")
	tokenStr = strings.TrimPrefix(tokenStr, "Bearer ")
	tokenStr = strings.TrimPrefix(tokenStr, "DPoP ")
	return strings.TrimLeft(tokenStr, " ") // RFC 7235 allows more than one
}

// ValidateRaw validates the given token and returns what it carries.
func (o *OAuthServer) ValidateRaw(
	ctx context.Context,
	token string,
) (*authn.CredentialInfo, bool, error) {
	// fosite parses it with go-jose.
	if err := signedtoken.Check(token); err != nil {
		return nil, false, fmt.Errorf("invalid or expired token: %w", err)
	}
	_, ar, err := o.provider.IntrospectToken(
		ctx,
		token,
		fosite.AccessToken,
		newSession(),
	)
	if err != nil {
		return nil, false, fmt.Errorf("invalid or expired token: %w", err)
	}
	// Get the DID from the session subject (stored in JWT)
	session := ar.GetSession().(*oauth2.JWTSession)
	if session.JWTClaims == nil {
		return nil, false, fmt.Errorf("JWT claims not found")
	}

	did := session.JWTClaims.Subject
	if did == "" {
		return nil, false, fmt.Errorf("DID not found in JWT")
	}

	authorizer, _ := session.JWTClaims.Extra[authorizerClaim].(string)
	credInfo := &authn.CredentialInfo{
		Subject:    syntax.DID(did),
		Method:     authn.ValidatorMethodOAuth,
		ExpiresAt:  session.GetExpiresAt(fosite.AccessToken),
		Scopes:     []string(ar.GetGrantedScopes()),
		Authorizer: syntax.DID(authorizer),
	}

	return credInfo, true, nil
}

// HandleAuthServerMetadata serves the OAuth 2.0 Authorization Server Metadata
// document at /.well-known/oauth-authorization-server.
func (o *OAuthServer) HandleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(r.Context(), w, http.StatusOK, buildAuthServerMetadata(o.issuer))
}

// HandleProtectedResourceMetadata serves the OAuth 2.0 Protected Resource
// Metadata document at /.well-known/oauth-protected-resource.
func (o *OAuthServer) HandleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(r.Context(), w, http.StatusOK, buildProtectedResourceMetadata(o.issuer))
}
