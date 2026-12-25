// Package oauthserver provides an OAuth 2.0 authorization server implementation
// that initiates a confidential client atproto OAuth flow
package oauthserver

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/signedtoken"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
	"github.com/ory/fosite"
	"github.com/ory/fosite/compose"
	"github.com/ory/fosite/handler/oauth2"
	"github.com/ory/fosite/token/hmac"
	"go.laravel.com/inertia"
	"go.laravel.com/web"
	"go.opentelemetry.io/otel/metric"
	"gorm.io/gorm"
)

const (
	disambiguationPath = "/ui/login/disambiguate"
	consentPath        = "/ui/login/consent"
	opensocialPath     = "/ui/login/opensocial"
	createGroupPath    = "/ui/login/create-group"
)

const accessTokenLifetime = 15 * time.Minute

// loginHop is the flow a provider redirect was started for. Exactly one of
// RequestKey and Return is set.
type loginHop struct {
	// RequestKey names the authorization request being signed in for.
	RequestKey string `json:"r"`
	// Return is the path on pear to go back to, for a sign-in outside an
	// authorization request.
	Return           string     `json:"t,omitempty"`
	ProviderStateKey string     `json:"p"`
	Subject          syntax.DID `json:"s"`
	GroupAuthorizer  syntax.DID `json:"a,omitempty"`
	// Create is the group a prompt=create login creates once GroupAuthorizer,
	// its creator, has signed in.
	Create *pendingGroup `json:"c,omitempty"`
}

// person is who signs in at the provider: a group's authorizer, else the
// subject.
func (h loginHop) person() syntax.DID { return cmp.Or(h.GroupAuthorizer, h.Subject) }

type loginProof struct {
	RequestKey string     `json:"r"`
	Subject    syntax.DID `json:"s"`
	Authorizer syntax.DID `json:"a,omitempty"`
}

// person is who proved who they are: a group's authorizer, else the subject.
func (p loginProof) person() syntax.DID { return cmp.Or(p.Authorizer, p.Subject) }

// OAuthServer implements an OAuth 2.0 authorization server with AT Protocol integration.
// It handles OAuth authorization flows, token issuance, and integrates with DPoP
// for proof-of-possession token binding.
type OAuthServer struct {
	// Metrics
	metrics *metrics

	provider fosite.OAuth2Provider
	// config is the provider's configuration, which authorizeError reads as
	// fosite's own error writer does.
	config      *fosite.Config
	loginRouter *login.Router      // Routes login flows by org login method
	directory   identity.Directory // AT Protocol identity directory for handle resolution
	storage     *store

	// flows holds the state of browser sign-ins in progress, per request.
	flows *flowStore

	// issuer origin (https URL, no path) the discovery metadata is built from.
	issuer string
	// groups serves Atmosphere Groups.
	groups Groups
	// groupCreator creates groups for prompt=create; nil turns it off.
	groupCreator GroupCreator

	// signin keeps who is signed in to a browser.
	signin *signin.Service

	// credentialProviders says which providers an app may request credential
	// scopes for; nil allows none.
	credentialProviders connections.Providers
	// credentials lists the connections consent offers; nil grants no
	// credential scope.
	credentials connections.Store
	// connections offers, narrows and connects those credentials.
	connections *connections.Service

	// now is the clock sign-ins are recorded and expire by.
	now func() time.Time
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
//   - loginRouter: Routes login flows by DID service endpoint
//   - directory: AT Protocol identity directory for resolving handles to DIDs
//   - db: GORM database connection for storing OAuth sessions
//   - kv: short-lived OAuth flow state (pushed requests, authorization codes,
//     and, under its own namespace, browser sign-ins in progress; see
//     flowStore); the caller passes a store already namespaced for this server
//   - issuer: this server's issuer origin (an https URL with no path), from
//     which the endpoint URLs in the discovery metadata and the token endpoint
//     URL (used to validate the "aud" claim of JWT Bearer assertions) are built
//   - emailResolver: resolves work-email login hints; nil disables them
//   - opts: optional settings, such as [WithCredentialProviders]
//
// loginRouter also drives the sign-in step for the MCP endpoints' handle
// prompt (see mcpAuthorizeSubmit): both endpoint sets authenticate the
// user the same way, through whichever login method their org configures.
//
// Returns a configured OAuthServer ready to handle authorization requests.
func NewOAuthServer(
	secret []byte,
	loginRouter *login.Router,
	directory identity.Directory,
	db *gorm.DB,
	kv keyval.Store,
	meter metric.Meter,
	issuer string,
	approvedJwtBearerClients ApprovedClientStore,
	groups Groups,
	groupCreator GroupCreator,
	emailResolver signin.EmailIdentityResolver,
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
	}

	privateKey, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), secret)
	if err != nil {
		return nil, fmt.Errorf("failed to parse private key: %w", err)
	}
	strategy := compose.NewOAuth2JWTStrategy(func(ctx context.Context) (any, error) {
		return privateKey, nil
	}, oauth2.NewHMACSHAStrategy(&hmac.HMACStrategy{Config: config}, config), config)
	storage, err := newStore(db, approvedJwtBearerClients, clientmetadata.NewResolver(), kv)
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
		config:       config,
		loginRouter:  loginRouter,
		flows:        newFlowStore(kv),
		directory:    directory,
		storage:      storage,
		issuer:       issuer,
		groups:       groups,
		groupCreator: groupCreator,
		now:          time.Now,
	}
	o.signin, err = signin.New(
		directory, emailResolver, meter,
		// Not o.now itself, so that tests can set it later.
		func() time.Time { return o.now() },
	)
	if err != nil {
		return nil, err
	}
	for _, opt := range opts {
		opt(o)
	}
	config.ClientAuthenticationStrategy = o.authenticateClient
	if config.JWKSFetcherStrategy == nil {
		// fosite's own would take keys of any size.
		config.JWKSFetcherStrategy = newKeyFetcher(httpx.NewClient())
	}
	o.connections = connections.New(
		o.credentials, o.credentialProviders, o.groups, consents{o}, kv, issuer,
	)
	return o, nil
}

func fositeErrReason(err error) string {
	if rfcErr, ok := errors.AsType[*fosite.RFC6749Error](err); ok {
		return rfcErr.ErrorField // "invalid_grant", "invalid_client", etc.
	}
	return "unknown"
}

// authorize processes OAuth 2.0 authorization requests from the client.
//
// This handler initiates the authorization flow by:
//  1. Validating the client's authorize request
//  2. Resolving the user's atproto handle
//  3. Initiating authorization with the user's PDS
//  4. Binding the request to this browser's session in the flow store
//  5. Redirecting to the PDS for user authentication
//
// The request must include a "handle" form parameter with the user's handle
// (e.g., "alice.bsky.social").
//
// Returns an error if the authorization request is invalid or if any step in the
// authorization process fails. OAuth-specific errors are returned in the OAuth
// error format.
func (o *OAuthServer) authorize(r *web.Request) *web.Response {
	ctx := r.Context()
	requester, requestKey, stop := o.retrieveAuthorizeRequest(r)
	if stop != nil {
		return stop
	}
	if asksToCreate(requester) && o.groupCreator != nil {
		hint := o.signInHintFor(r.Request, requester, "")
		if err := o.flows.saveHint(ctx, requestKey, signin.Browser(r), hint); err != nil {
			o.metrics.authorizeErr(ctx, err, "save_hint")
			return web.Abortf(http.StatusInternalServerError, "failed to save hint: %w", err)
		}
		return webui.SeeOther(pagePath(createGroupPath, requestKey))
	}
	did := syntax.DID(requester.GetSession().GetSubject())
	if did == "" {
		return webui.SeeOther(pagePath(disambiguationPath, requestKey))
	}
	isGroupAccount, err := o.isGroupAccount(ctx, did)
	if err != nil {
		o.metrics.authorizeErr(ctx, err, "check_group_account")
		return web.Abortf(http.StatusInternalServerError, "failed to check group account: %w", err)
	}
	if isGroupAccount {
		hint := o.signInHintFor(r.Request, requester, did)
		if err := o.flows.saveHint(ctx, requestKey, signin.Browser(r), hint); err != nil {
			o.metrics.authorizeErr(ctx, err, "save_hint")
			return web.Abortf(http.StatusInternalServerError, "failed to save hint: %w", err)
		}
		return webui.SeeOther(pagePath(opensocialPath, requestKey))
	}
	redirect, state, providerStateKey, err := o.loginRouter.Authorize(ctx, did)
	if err != nil {
		o.metrics.authorizeErr(ctx, err, "begin_login")
		return web.Abortf(http.StatusInternalServerError, "failed to begin login: %w", err)
	}
	if err := o.flows.saveHop(ctx, state, signin.Browser(r), loginHop{
		RequestKey: requestKey, Subject: did, ProviderStateKey: providerStateKey,
	}); err != nil {
		o.metrics.authorizeErr(ctx, err, "bind_login")
		return web.Abortf(http.StatusInternalServerError, "failed to save login: %w", err)
	}
	o.metrics.authorizeSuccess(ctx)
	// Redirect to the provider untouched: pdsoauth already put its own state
	// inside the request it pushed to the PDS, and appending ours would be both
	// ignored and ambiguous on the way back.
	return webui.SeeOther(redirect)
}

// retrieveAuthorizeRequest finds the authorization request r continues, and
// its key, and binds the request to this browser's session so the latest
// browser to start a request is the one that finishes it. A non-nil response
// means stop.
func (o *OAuthServer) retrieveAuthorizeRequest(
	r *web.Request,
) (fosite.AuthorizeRequester, string, *web.Response) {
	ctx := r.Context()
	// nil until it is known without reading it back, which would fetch the
	// client's metadata again.
	var requester fosite.AuthorizeRequester
	requestKey := r.FormValue("request_uri")
	// A pushed request was validated when it was pushed. It is used as it is
	// stored, and never given to fosite with the URL's parameters, which would
	// mix the two. The URL may still name who is asked to sign in
	// (disambiguation).
	if requestKey == "" && r.FormValue("response_type") == "code" {
		// non-par authorize requests start with /oauth/authorize with a "code" response_type
		loginHint := r.URL.Query().Get("login_hint")
		if loginHint == "" {
			loginHint = r.URL.Query().Get("handle")
		}
		o.normalizeLoopbackRedirect(ctx, r.Form)
		did, err := o.signin.Resolve(ctx, loginHint)
		if err != nil {
			return nil, "", web.Abortf(http.StatusBadRequest, msgAccountNotFound)
		}
		var stop *web.Response
		if requester, stop = o.newAuthorizeRequest(ctx, r.Form); stop != nil {
			return nil, "", stop
		}
		if stop := refuseInvalidClient(ctx, requester.GetClient()); stop != nil {
			return nil, "", stop
		}
		if err := o.checkCredentialScopes(requester.GetRequestedScopes()); err != nil {
			return nil, "", o.authorizeError(ctx, requester, err)
		}
		requester.SetRequestedAudience(nil) // see HandlePAR
		sess := newSession()
		sess.SetSubject(did.String())
		requester.SetSession(sess)
		// for non-par, create a fake PAR session to persist it
		requestKey = requester.GetID()
		if err := o.storage.CreatePARSession(ctx, requestKey, requester); err != nil {
			return nil, "", web.Abortf(
				http.StatusInternalServerError, "failed to save request session: %w", err,
			)
		}
	}
	if requestKey == "" {
		return nil, "", web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	if r.FormValue("disambiguation") != "" {
		did, err := o.signin.Resolve(ctx, r.FormValue("disambiguation"))
		if err != nil {
			return nil, "", web.Abortf(http.StatusBadRequest, msgAccountNotFound)
		}
		if err := o.storage.UpdatePARSessionSubject(ctx, requestKey, did); err != nil {
			return nil, "", web.Abortf(
				http.StatusInternalServerError, "failed to update PAR subject: %w", err,
			)
		}
		requester = nil
	}
	if requester == nil {
		var err error
		if requester, err = o.storage.GetPARSession(ctx, requestKey); err != nil {
			return nil, "", web.Abortf(http.StatusBadRequest, msgRequestExpired)
		}
		if stop := refuseRedirect(ctx, requester); stop != nil {
			return nil, "", stop
		}
	}
	if r.FormValue("client_id") != "" {
		if r.FormValue("client_id") != requester.GetClient().GetID() {
			return nil, "", web.Abortf(http.StatusBadRequest, msgClientMismatch)
		}
	}
	if err := o.flows.bind(ctx, requestKey, signin.Browser(r)); err != nil {
		return nil, "", web.Abortf(
			http.StatusInternalServerError,
			"failed to bind request: %w",
			err,
		)
	}
	return requester, requestKey, nil
}

// newAuthorizeRequest is fosite's NewAuthorizeRequest for a form whose request
// object, if any, is fit to be parsed. fosite gets only the form, since it would
// go on reading the body of the request it came with. A non-nil response means
// stop.
func (o *OAuthServer) newAuthorizeRequest(
	ctx context.Context, form url.Values,
) (fosite.AuthorizeRequester, *web.Response) {
	if err := checkToken(form.Get("request"), fosite.ErrInvalidRequestObject); err != nil {
		return nil, o.authorizeError(ctx, nil, err)
	}
	ar, err := o.provider.NewAuthorizeRequest(ctx, &http.Request{Form: form})
	// Before err, which would be sent to the redirect URI.
	if stop := refuseRedirect(ctx, ar); stop != nil {
		return nil, stop
	}
	if err != nil {
		return nil, o.authorizeError(ctx, ar, err)
	}
	return ar, nil
}

// HandlePAR processes RFC 9126 Pushed Authorization Requests. The client POSTs
// the authorization request parameters (form-encoded, or JSON — see
// parRequestBody) and receives a
// request_uri it can then hand to the authorization endpoint. PAR is supported
// but not required, so clients may also call /oauth/authorize directly.
func (o *OAuthServer) HandlePAR(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess := newSession()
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
	did, err := o.signin.Resolve(ctx, r.FormValue("login_hint"))
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to resolve login hint", err)
		return
	}
	sess.SetSubject(did.String())
	if err := checkToken(r.FormValue("request"), fosite.ErrInvalidRequestObject); err != nil {
		logError(ctx, err)
		o.provider.WritePushedAuthorizeError(ctx, w, nil, err)
		return
	}
	req, err := o.provider.NewPushedAuthorizeRequest(ctx, r)
	if err != nil {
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
	if isRefusedRedirect(req.GetRedirectURI().String()) {
		err := fosite.ErrInvalidRequest.WithHint(
			"The redirect URI must lead to another site, or to an app.",
		)
		logError(ctx, err, "client_id", req.GetClient().GetID())
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	if err := o.checkCredentialScopes(req.GetRequestedScopes()); err != nil {
		logError(ctx, err)
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	// Only the MCP door lets a client choose its audience, with resource. Here
	// fosite's own audience parameter is ignored: an MCP client would be granted
	// what it named, unchecked.
	req.SetRequestedAudience(nil)
	resp, err := o.provider.NewPushedAuthorizeResponse(ctx, req, sess)
	if err != nil {
		logError(ctx, err)
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	o.provider.WritePushedAuthorizeResponse(ctx, w, req, resp)
}

// callback processes the OAuth callback from the user's PDS.
//
// This handler completes the authorization flow by:
//  1. Retrieving the stored authorization request context from the flow store
//  2. Exchanging the authorization code for access and refresh tokens from the PDS
//  3. Storing the tokens in the user session
//  4. Generating an OAuth authorization response
//  5. Redirecting back to the original OAuth client with an authorization code
//
// The callback URL must include "code" and "iss" query parameters from the PDS.
//
// Returns an error if:
//   - The session is invalid or expired
//   - The authorization code exchange fails
//   - The response cannot be generated
func (o *OAuthServer) callback(r *web.Request) *web.Response {
	ctx := r.Context()

	// Resume the flow this callback's state belongs to, which may not be the
	// most recent one if a nested sign-in ran in between.
	hop, ok := o.flows.takeHop(ctx, r.URL.Query().Get("state"), signin.Browser(r))
	if !ok {
		return web.Abortf(http.StatusBadRequest, "unknown or expired login state")
	}
	if hop.Return != "" {
		return o.completeSignIn(r, hop)
	}
	requester, err := o.storage.GetPARSession(ctx, hop.RequestKey)
	if err != nil || requester.GetSession().GetSubject() != hop.Subject.String() {
		return web.Abortf(
			http.StatusBadRequest,
			"login no longer matches the authorization request",
		)
	}
	if stop := refuseRedirect(ctx, requester); stop != nil {
		return stop
	}
	if hop.Create != nil {
		// The creator signed in: create their group, and authorize this
		// request as the group through them.
		requester, res := o.completeGroupCreate(r, hop)
		if requester == nil {
			return res
		}
		return o.continueToConsent(r, hop, requester)
	}

	isGroupAccount, err := o.isGroupAccount(ctx, hop.Subject)
	if err != nil {
		o.metrics.callbackErr(ctx, err, "check_group_account")
		return web.Abortf(http.StatusInternalServerError, "failed to check group account: %w", err)
	}
	if isGroupAccount != (hop.GroupAuthorizer != "") {
		return web.Abortf(
			http.StatusBadRequest, "login type no longer matches the authorization request",
		)
	}
	if stop := o.completeLogin(r, hop); stop != nil {
		return stop
	}
	if isGroupAccount {
		if stop := o.requireGroupAuthorizer(ctx, hop.Subject, hop.GroupAuthorizer); stop != nil {
			return stop
		}
	}
	return o.continueToConsent(r, hop, requester)
}

// startLogin sends the person hop names to sign in with their login provider,
// whose redirect back resumes hop (see callback).
func (o *OAuthServer) startLogin(r *web.Request, hop loginHop) *web.Response {
	ctx := r.Context()
	redirect, state, providerStateKey, err := o.loginRouter.Authorize(ctx, hop.person())
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to begin login: %w", err)
	}
	hop.ProviderStateKey = providerStateKey
	if err := o.flows.saveHop(ctx, state, signin.Browser(r), hop); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save login: %w", err)
	}
	return inertia.Location(redirect)
}

// completeLogin finishes the login provider exchange the callback r answers,
// and signs the person hop names in to the browser. A non-nil response means
// stop.
func (o *OAuthServer) completeLogin(r *web.Request, hop loginHop) *web.Response {
	ctx := r.Context()
	err := o.loginRouter.Exchange(ctx, hop.person(), r.URL.Query(), hop.ProviderStateKey)
	if errors.Is(err, login.ErrWrongAccount) {
		o.metrics.callbackErr(ctx, err, "complete_login")
		// The page only says which way it went wrong; the log keeps the
		// accounts involved, as httpx.WriteUnauthorized did.
		slog.WarnContext(
			ctx, "unauthorized", "msg", "signed in with a different account", "err", err,
		)
		return web.Abortf(http.StatusUnauthorized, "signed in with a different account")
	}
	if err != nil {
		o.metrics.callbackErr(ctx, err, "complete_login")
		return web.Abortf(http.StatusInternalServerError, "failed to complete login: %w", err)
	}
	o.signin.SignIn(r, hop.person())
	return nil
}

// continueToConsent sends the user on to approve or deny requester, the request
// hop signed in for. It does so also when the request asks for no scopes:
// anyone can register a client under any name, and send someone a link that
// signs them in to it, so they must see who is asking before it gets a code.
func (o *OAuthServer) continueToConsent(
	r *web.Request, hop loginHop, requester fosite.AuthorizeRequester,
) *web.Response {
	ctx := r.Context()
	// Consent must use this request and the account just authenticated, not an
	// account provided in the consent URL or a later parallel sign-in.
	if err := o.flows.saveProof(ctx, signin.Browser(r), loginProof{
		RequestKey: hop.RequestKey,
		// Not hop.Subject, which for a group just created is its creator.
		Subject:    subjectOf(requester),
		Authorizer: hop.GroupAuthorizer,
	}); err != nil {
		o.metrics.callbackErr(ctx, err, "save_proof")
		return web.Abortf(http.StatusInternalServerError, "failed to save login: %w", err)
	}
	o.metrics.callbackSuccess()
	return webui.SeeOther(pagePath(consentPath, hop.RequestKey))
}

// issuerFor returns the "iss" this server should identify itself as for an
// authorize response, which depends on which endpoint set the client
// belongs to: a client dynamically registered through the MCP endpoints
// (see HandleMCPRegister) gets the MCP issuer, everything else (atproto
// client-id metadata and JWT-bearer allow-listed clients) gets the atproto
// one. The two endpoint sets otherwise share this exact same authorize/token
// pipeline — see callback and HandleToken.
func (o *OAuthServer) issuerFor(client fosite.Client) string {
	if _, ok := client.(*dynamicClient); ok {
		return o.MCPIssuer()
	}
	return o.issuer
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
		// fosite's token handler reads r.PostForm. ParseForm then derives
		// r.Form from it plus the URL query, rather than parsing the body.
		r.PostForm = body.formValues()
	}
	if err := parseForm(r); err != nil {
		logError(ctx, err)
		o.provider.WriteAccessError(ctx, w, nil, err)
		return
	}
	o.normalizeLoopbackRedirect(ctx, r.PostForm)
	if isJWTBearer(r.PostForm) {
		if err := checkToken(r.PostForm.Get("assertion"), fosite.ErrInvalidGrant); err != nil {
			logError(ctx, err)
			o.provider.WriteAccessError(ctx, w, nil, err)
			return
		}
	}
	req, err := o.provider.NewAccessRequest(ctx, r, newSession())
	if err != nil {
		logError(ctx, err)
		o.provider.WriteAccessError(ctx, w, req, err)
		return
	}
	if req.GetGrantTypes().ExactOne("refresh_token") {
		o.metrics.refreshTokenRequestCtr.Add(ctx, 1)
	}
	resp, err := o.provider.NewAccessResponse(ctx, req)
	if err != nil {
		logError(ctx, err)
		o.provider.WriteAccessError(ctx, w, req, err)
		return
	}
	if req.GetGrantTypes().ExactOne("authorization_code") {
		subjectDID := syntax.DID(req.GetSession().GetSubject())
		isGroup, err := o.isGroupAccount(ctx, subjectDID)
		if err != nil {
			logError(ctx, err)
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to check group: %w", err))
			return
		}
		if isGroup {
			clientID := req.GetClient().GetID()
			grantedScopes := []string(req.GetGrantedScopes())
			if err := o.groups.RecordAppAccess(
				ctx, subjectDID, clientID, grantedScopes,
			); err != nil {
				logError(ctx, err)
				httpx.WriteServerError(ctx, w, fmt.Errorf("failed to grant app access: %w", err))
				return
			}
		}
	}
	resp.SetExtra("sub", req.GetSession().GetSubject())
	// The atproto OAuth client requires DPoP-bound tokens and rejects any
	// token_type other than "DPoP"; MCP clients expect plain bearer tokens.
	// Habitat does not yet enforce DPoP server-side (tokens remain bearer
	// tokens in practice either way), but we advertise the type each client
	// kind expects.
	// TODO: implement real DPoP proof validation and key binding.
	tokenType := "DPoP"
	if _, ok := req.GetClient().(*dynamicClient); ok {
		tokenType = "Bearer"
	}
	resp.SetTokenType(tokenType)
	o.provider.WriteAccessResponse(ctx, w, req, resp)
}

// consent processes the user's approval of the requested OAuth scopes, sent
// by the consent page's form for the request its request field names. It:
//  1. Grants all requested scopes
//  2. Creates the OAuth authorization response, redirecting the user agent
//     back to the client application with an authorization code.
func (o *OAuthServer) consent(r *web.Request) *web.Response {
	form, err := r.Bind[requestForm]()
	if err != nil {
		return web.Fail(err)
	}
	requester, proof, stop := o.consentRequest(r, form.Request)
	if stop != nil {
		return stop
	}
	return o.finishAuthorize(r, form.Request, requester, proof.Authorizer, form.Credentials)
}

// denyConsent answers the client that the user denied its request, sent by the
// consent page for the request its request field names. Unlike consent it
// doesn't check who is signed in: a request may always be turned down in the
// browser it belongs to.
func (o *OAuthServer) denyConsent(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[requestForm]()
	if err != nil {
		return web.Fail(err)
	}
	requester, stop := o.pageRequest(r, form.Request)
	if stop != nil {
		return stop
	}
	if err := o.storage.DeletePARSession(ctx, form.Request); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to delete request: %w", err)
	}
	return o.errorResponse(ctx, requester, fosite.ErrAccessDenied.WithHint(
		"The user denied the request.",
	))
}

// consentRequest is pageRequest for the consent page and its forms, which also
// need who signed in for the request (see consentProof).
func (o *OAuthServer) consentRequest(
	r *web.Request, requestKey string,
) (fosite.AuthorizeRequester, loginProof, *web.Response) {
	requester, stop := o.pageRequest(r, requestKey)
	if stop != nil {
		return nil, loginProof{}, stop
	}
	proof, stop := o.consentProof(r, requestKey, requester)
	return requester, proof, stop
}

// consentProof returns who signed in for requestKey in this browser, if they
// are still signed in and may approve it. A non-nil response means stop.
func (o *OAuthServer) consentProof(
	r *web.Request, requestKey string, requester fosite.AuthorizeRequester,
) (loginProof, *web.Response) {
	ctx := r.Context()
	proof, ok := o.flows.proof(ctx, requestKey, signin.Browser(r))
	// The proof outlasts their sign-in, so that is checked too.
	if !ok || proof.Subject == "" || !o.signin.IsSignedIn(r, proof.person()) {
		return loginProof{}, web.Abortf(
			http.StatusUnauthorized,
			"complete sign-in before approving access",
		)
	}
	if requester.GetSession().GetSubject() != proof.Subject.String() {
		return loginProof{}, web.Abortf(
			http.StatusBadRequest, "login no longer matches the authorization request",
		)
	}
	if proof.Authorizer != "" {
		if stop := o.requireGroupAuthorizer(ctx, proof.Subject, proof.Authorizer); stop != nil {
			return loginProof{}, stop
		}
	}
	return proof, nil
}

// finishAuthorize grants the requester's requested scopes and returns the
// fosite authorize response, redirecting the user agent back to the client
// application with an authorization code. It deletes the underlying PAR
// session, since the authorization request is now complete. chosen is the
// connections the member ticked for each credential provider; see
// [connections.Service.Narrow].
func (o *OAuthServer) finishAuthorize(
	r *web.Request,
	requestKey string,
	requester fosite.AuthorizeRequester,
	authorizer syntax.DID,
	chosen map[string][]string,
) *web.Response {
	ctx := r.Context()
	subject, err := syntax.ParseDID(requester.GetSession().GetSubject())
	if err != nil {
		o.metrics.callbackErr(ctx, err, "parse_did")
		return web.Abortf(http.StatusInternalServerError, "failed to parse stored subject: %w", err)
	}
	grantable, stop := o.grantableScopes(
		ctx, subject, authorizer, requester.GetRequestedScopes(),
	)
	if stop != nil {
		return stop
	}
	scopes, stop := o.narrowedScopes(ctx, subject, grantable, chosen)
	if stop != nil {
		return stop
	}
	if err := o.storage.DeletePARSession(ctx, requestKey); err != nil {
		o.metrics.callbackErr(ctx, err, "delete_request")
		return web.Abortf(http.StatusInternalServerError, "failed to delete request: %w", err)
	}

	for _, scope := range scopes {
		requester.GrantScope(scope)
	}
	for _, audience := range grantedAudience(
		requester.GetClient(), requester.GetRequestedAudience(), scopes, o.mcpResource(),
	) {
		requester.GrantAudience(audience)
	}

	resp, err := o.provider.NewAuthorizeResponse(ctx, requester, &session{
		Subject:    subject.String(),
		Authorizer: authorizer.String(),
		ClientID:   requester.GetClient().GetID(),
		Scopes:     scopes,
	})
	if err != nil {
		o.metrics.callbackErr(ctx, err, fositeErrReason(err))
		return web.Abortf(http.StatusInternalServerError, "failed to create response: %w", err)
	}
	resp.AddParameter("iss", o.issuerFor(requester.GetClient())) // RFC 9207
	o.metrics.callbackSuccess()
	return authorizeRedirect(requester, resp)
}

// narrowedScopes is the scopes a session carries once the member's choice of
// connections is applied to g's credential scopes. A non-nil response means
// stop: the choice named a connection the member was not offered, or nothing
// remains to grant.
func (o *OAuthServer) narrowedScopes(
	ctx context.Context,
	subject syntax.DID,
	g connections.Grantable,
	chosen map[string][]string,
) ([]string, *web.Response) {
	scopes, err := o.connections.Narrow(ctx, subject, g, chosen)
	if errors.Is(err, connections.ErrNotOffered) {
		return nil, web.Abortf(http.StatusBadRequest, "choose from the connections offered")
	}
	if err != nil {
		return nil, web.Abortf(
			http.StatusInternalServerError,
			"failed to list credentials: %w",
			err,
		)
	}
	if len(scopes) == 0 && len(g.Granted) > 0 {
		return nil, web.Abortf(
			http.StatusUnauthorized,
			"your roles grant none of the requested access",
		)
	}
	return scopes, nil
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

// subjectOf returns the account requester is for: a person, or the group a
// group sign-in request is for.
func subjectOf(requester fosite.AuthorizeRequester) syntax.DID {
	return syntax.DID(requester.GetSession().GetSubject())
}

// opensocial takes the member signing in for a group from the opensocial
// page, and sends them to sign in at their PDS.
func (o *OAuthServer) opensocial(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[handleForm]()
	if err != nil {
		return web.Fail(err)
	}
	requestKey := form.Request
	requester, stop := o.pageRequest(r, requestKey)
	if stop != nil {
		return stop
	}
	orgDID := subjectOf(requester)
	// The client named the member signing in: that's who signs in.
	memberID := o.flows.hint(ctx, requestKey, signin.Browser(r)).DID
	if memberID == "" {
		// The page leaves the field optional in the browser so an empty
		// submit lands here and gets a message beside the field, rather than
		// the Error page requireGroupAuthorizer would show.
		page := pagePath(opensocialPath, requestKey)
		if strings.TrimSpace(form.Handle) == "" {
			return webui.FormError(page, "handle", "Enter your handle.")
		}
		memberID, err = o.signin.Resolve(ctx, form.Handle)
		if err != nil {
			return webui.FormError(page, "handle", msgHandleNotFound)
		}
	}
	if stop := o.requireGroupAuthorizer(ctx, orgDID, memberID); stop != nil {
		return stop
	}
	return o.startLogin(r, loginHop{
		RequestKey: requestKey, Subject: orgDID, GroupAuthorizer: memberID,
	})
}

func (o *OAuthServer) requireGroupAuthorizer(
	ctx context.Context,
	group, authorizer syntax.DID,
) *web.Response {
	if authorizer == "" {
		return web.Abortf(http.StatusUnauthorized, "sign in with an admin account")
	}
	member, err := o.groups.IsMember(ctx, group, authorizer)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to check membership: %w", err)
	}
	if !member {
		return web.Abortf(http.StatusUnauthorized, "not a member of this group")
	}
	return nil
}
