// Package oauthserver provides an OAuth 2.0 authorization server implementation
// that initiates a confidential client atproto OAuth flow
package oauthserver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/go-jose/go-jose/v3/jwt"
	"github.com/gorilla/sessions"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/usersession"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/ory/fosite"
	"github.com/ory/fosite/compose"
	"github.com/ory/fosite/handler/oauth2"
	"github.com/ory/fosite/token/hmac"
	"go.opentelemetry.io/otel/metric"
	"gorm.io/gorm"
)

const (
	// this is the cookie name.
	// TODO: hardcoding this means that only one oauth flow per browser can be in progress at a time
	sessionName = "auth-session"

	disambiguationPath = "/ui/login/disambiguate"
	consentPath        = "/ui/login/consent"
	opensocialPath     = "/ui/login/opensocial"
	createGroupPath    = "/ui/login/create-group"

	// requestKeyCookie holds the opaque key of the in-flight authorization
	// request row. It is what lets the callback find the request without
	// trusting the `state` the PDS echoes back — that state belongs to
	// pdsoauth's own OAuth flow, not to ours.
	requestKeyCookie = "request_key"
	// loginHopsCookie holds, keyed by the OAuth `state` each login-provider hop
	// will echo back on its callback, the request key and provider state that
	// hop belongs to. request_key only describes the most recent request, so
	// without this a nested sign-in (e.g. the member's PDS login
	// that pear runs against itself inside an opensocial org login) would
	// overwrite the outer flow and the callback would resume the wrong request.
	loginHopsCookie = "login_hops"
	// loginProofCookie is set only after a provider authenticated the account.
	loginProofCookie = "login_proof"
	// signInHintCookie holds who the create-group and group sign-in pages
	// prefill as the person signing in (see signInHint).
	signInHintCookie = "sign_in_hint"
	// createGroupFormCookie holds the create-group page's last submission
	// (see createGroupForm).
	createGroupFormCookie = "create_group_form"
)

// loginHop is the flow a provider redirect was started for.
type loginHop struct {
	RequestKey       string     `json:"r"`
	ProviderStateKey string     `json:"p"`
	Subject          syntax.DID `json:"s"`
	GroupAuthorizer  syntax.DID `json:"a,omitempty"`
	// Create is the group a prompt=create login creates once GroupAuthorizer,
	// its creator, has signed in.
	Create *pendingGroup `json:"c,omitempty"`
	// ReturnTo, when set, marks a first-party sign-in from pear's own pages
	// (see HandleUserSessionSignIn): the hop has no RequestKey, and its
	// callback starts a session for Subject and sends the browser here.
	ReturnTo string `json:"t,omitempty"`
}

// saveLoginHop binds the provider's state to the outer request, its subject,
// and, for group login, the expected personal account.
func saveLoginHop(
	session *sessions.Session,
	state string,
	hop loginHop,
) error {
	if state == "" {
		return errors.New("login provider returned no state")
	}
	hops := loadLoginHops(session)
	hops[state] = hop
	b, err := json.Marshal(hops)
	if err != nil {
		return err
	}
	session.Values[loginHopsCookie] = string(b)
	return nil
}

func takeLoginHop(session *sessions.Session, state string) (loginHop, bool) {
	hops := loadLoginHops(session)
	hop, ok := hops[state]
	if state == "" || !ok || hop.Subject == "" {
		return loginHop{}, false
	}
	delete(hops, state)
	if b, err := json.Marshal(hops); err == nil {
		session.Values[loginHopsCookie] = string(b)
	}
	return hop, true
}

type loginProof struct {
	RequestKey string     `json:"r"`
	Subject    syntax.DID `json:"s"`
	Authorizer syntax.DID `json:"a,omitempty"`
}

// pendingRequestKey returns the key of the authorization request session's
// request-key cookie names, empty for none.
func pendingRequestKey(session *sessions.Session) string {
	key, _ := session.Values[requestKeyCookie].(string)
	return key
}

func loadLoginHops(session *sessions.Session) map[string]loginHop {
	hops := map[string]loginHop{}
	if raw, ok := session.Values[loginHopsCookie].(string); ok {
		_ = json.Unmarshal([]byte(raw), &hops)
	}
	return hops
}

// EmailIdentityResolver resolves a work email typed as a login hint to the
// identity provisioned for it (see identity.EmailResolver).
type EmailIdentityResolver interface {
	ResolveEmailIdentity(ctx context.Context, email emaildomain.Email) (*identity.Identity, error)
}

// UserSessions is the part of *usersession.Manager the OAuth server uses.
type UserSessions interface {
	Start(ctx context.Context, w http.ResponseWriter, r *http.Request, did syntax.DID) error
	Read(
		ctx context.Context, w http.ResponseWriter, r *http.Request,
	) (usersession.Session, bool, error)
	End(ctx context.Context, w http.ResponseWriter, r *http.Request) error
}

// OAuthServer implements an OAuth 2.0 authorization server with AT Protocol integration.
// It handles OAuth authorization flows, token issuance, and integrates with DPoP
// for proof-of-possession token binding.
type OAuthServer struct {
	// Metrics
	metrics *metrics

	provider    fosite.OAuth2Provider
	loginRouter *login.Router      // Routes login flows by org login method
	directory   identity.Directory // AT Protocol identity directory for handle resolution
	storage     *store

	// Cookie store for the request key and provider state across redirects
	sessionStore sessions.Store

	// issuer origin (https URL, no path) the discovery metadata is built from.
	issuer string
	// groups serves Atmosphere Groups; nil when a server has none.
	groups Groups
	// groupCreator creates groups for prompt=create; nil turns it off.
	groupCreator GroupCreator

	// emailResolver, if set, lets login hints be work emails.
	emailResolver EmailIdentityResolver

	// loginHint remembers who last signed in, so a later authorize request
	// without a login hint can skip the handle prompt (see HandleAuthorize).
	loginHint *loginHintCookie

	// userSessions holds pear's own browser session: started for the person
	// who signs in, ended by HandleForgetLogin.
	userSessions UserSessions

	// connectedServers lists members' connected MCP servers for an MCP
	// client's consent; nil when there are none (see WithConnectedServers).
	connectedServers ConnectedServers

	// access binds the callers VerifyMCPToken returns to this host's access
	// rules; without it they deny everything (see WithAccess).
	access *authn.Access

	// crossOrigin refuses state-changing requests other sites' pages send
	// (see refuseCrossOrigin).
	crossOrigin *http.CrossOriginProtection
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
//   - kv: short-lived OAuth flow state (pushed requests, authorization codes);
//     the caller passes a store already namespaced for this server
//   - issuer: this server's issuer origin (an https URL with no path), from
//     which the endpoint URLs in the discovery metadata and the token endpoint
//     URL (used to validate the "aud" claim of JWT Bearer assertions) are built
//   - emailResolver: resolves work-email login hints; nil disables them
//   - loginHintDomain: the Domain the signed-in user's login-hint cookie is
//     scoped to so sibling apps can read it (see LoginHintCookieName); empty
//     keeps it host-only
//   - userSessions: pear's browser sessions; HandleCallback starts one for
//     the person who signed in (an org's member, never the org) and
//     HandleForgetLogin ends it
//
// loginRouter also drives the sign-in step for the MCP endpoints' handle
// prompt (see HandleMCPAuthorizeSubmit): both endpoint sets authenticate the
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
	emailResolver EmailIdentityResolver,
	loginHintDomain CookieDomain,
	userSessions UserSessions,
) (*OAuthServer, error) {
	config := &fosite.Config{
		GlobalSecret:               secret,
		SendDebugMessagesToClients: true,
		RefreshTokenScopes:         []string{},
		ScopeStrategy:              scopeStrategy,
		TokenURL:                   issuer,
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
	storage, err := newStore(
		db, approvedJwtBearerClients, clientmetadata.NewResolver(), kv, issuer+MCPResourcePath,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create storage: %w", err)
	}

	oauthMetrics, err := newMetrics(meter)
	if err != nil {
		return nil, err
	}

	loginHint, err := newLoginHintCookie(secret, loginHintDomain, issuer)
	if err != nil {
		return nil, err
	}

	crossOrigin := http.NewCrossOriginProtection()
	if err := crossOrigin.AddTrustedOrigin(issuer); err != nil {
		return nil, fmt.Errorf("trust issuer origin: %w", err)
	}

	cookieStore := sessions.NewCookieStore(secret)
	cookieStore.Options = &sessions.Options{
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteNoneMode,
		MaxAge:   10 * 60,
	}

	return &OAuthServer{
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
		loginRouter:   loginRouter,
		sessionStore:  cookieStore,
		directory:     directory,
		storage:       storage,
		issuer:        issuer,
		groups:        groups,
		groupCreator:  groupCreator,
		emailResolver: emailResolver,
		loginHint:     loginHint,
		userSessions:  userSessions,
		crossOrigin:   crossOrigin,
	}, nil
}

// refuseCrossOrigin writes 403 and returns true when r is a state-changing
// request (any method but GET, HEAD and OPTIONS) sent from another origin's
// page, as the browser's Sec-Fetch-Site header, or failing that its Origin
// header, says. The flow cookie is SameSite=None, so without this a page on
// any site could post a form that acts on the browser's sign-in, such as
// approving a request a pear session just signed in. Requests with neither
// header, from pear's own pages in older browsers or from non-browser
// clients, pass.
func (o *OAuthServer) refuseCrossOrigin(w http.ResponseWriter, r *http.Request) bool {
	if err := o.crossOrigin.Check(r); err != nil {
		httpx.WriteError(r.Context(), w, "Forbidden", "cross-origin request", http.StatusForbidden)
		return true
	}
	return false
}

func fositeErrReason(err error) string {
	if rfcErr, ok := errors.AsType[*fosite.RFC6749Error](err); ok {
		return rfcErr.ErrorField // "invalid_grant", "invalid_client", etc.
	}
	return "unknown"
}

// HandleAuthorize processes OAuth 2.0 authorization requests from the client.
//
// This handler initiates the authorization flow by:
//  1. Validating the client's authorize request
//  2. Working out the account to sign in: the login_hint (or "handle")
//     parameter; without one, the account of the browser's pear session, or
//     else the remembered login (see LoginHintCookieName); without any, the
//     handle prompt (disambiguationPath)
//  3. Sending a group account to its sign-in page (opensocialPath), and a
//     prompt=create request to the create-group page
//  4. When the browser's pear session is for that account and may stand in
//     for its login (see sessionFor), skipping the provider and going
//     straight to the consent page (see continueWithSession)
//  5. Otherwise, storing the request context in a cookie session and
//     redirecting to the account's login provider, whose callback
//     (HandleCallback) continues the flow
//
// prompt=login and prompt=select_account ignore both the session and the
// remembered login. Errors are written directly to the response, in the
// OAuth error format where they are OAuth errors.
func (o *OAuthServer) HandleAuthorize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	session, err := o.sessionStore.Get(r, sessionName)
	if err != nil {
		o.metrics.authorizeErr(ctx, err, "get_cookie")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to get cookie: %w", err))
		return
	}
	requester, requestKey := o.retrieveAuthorizeRequest(w, r, session)
	if requester == nil {
		return
	}
	if asksToCreate(requester) && o.groupCreator != nil {
		if err := saveSignInHint(session, o.signInHintFor(r, requester, "")); err != nil {
			o.metrics.authorizeErr(ctx, err, "save_hint")
			httpx.WriteServerError(ctx, w, err)
			return
		}
		// A new request starts with an empty form.
		delete(session.Values, createGroupFormCookie)
		if err := session.Save(r, w); err != nil {
			o.metrics.authorizeErr(ctx, err, "save_cookie")
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
			return
		}
		http.Redirect(w, r, createGroupPath, http.StatusSeeOther)
		return
	}
	did := syntax.DID(requester.GetSession().GetSubject())
	// The browser's pear session can stand in for the provider login, for its
	// own account only (see sessionFor).
	sessionDID, hasSession := o.sessionFor(ctx, w, r, requester, o.loginRouter.SignedIn)
	// No login hint: sign in as the session's account, which outranks the
	// remembered one below.
	if did == "" && hasSession {
		if err := o.storage.UpdatePARSessionSubject(ctx, requestKey, sessionDID); err != nil {
			o.metrics.authorizeErr(ctx, err, "update_subject")
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to update PAR subject: %w", err))
			return
		}
		did = sessionDID
	}
	// No login hint: sign in as whoever last signed in through pear, unless the
	// client asked for the account prompt.
	usingRemembered := false
	if remembered, ok := o.loginHint.read(r); did == "" && ok && !asksForAccount(requester) {
		if err := o.storage.UpdatePARSessionSubject(ctx, requestKey, remembered.DID); err != nil {
			o.metrics.authorizeErr(ctx, err, "update_subject")
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to update PAR subject: %w", err))
			return
		}
		did = remembered.DID
		usingRemembered = true
	}
	if did == "" {
		if err := session.Save(r, w); err != nil {
			o.metrics.authorizeErr(ctx, err, "save_cookie")
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
			return
		}
		http.Redirect(w, r, disambiguationPath, http.StatusSeeOther)
		return
	}
	isGroupAccount, err := o.isGroupAccount(ctx, did)
	if err != nil {
		o.metrics.authorizeErr(ctx, err, "check_group_account")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to check group account: %w", err))
		return
	}
	if isGroupAccount {
		if err := saveSignInHint(session, o.signInHintFor(r, requester, did)); err != nil {
			o.metrics.authorizeErr(ctx, err, "save_hint")
			httpx.WriteServerError(ctx, w, err)
			return
		}
		if err := session.Save(r, w); err != nil {
			o.metrics.authorizeErr(ctx, err, "save_cookie")
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
			return
		}
		http.Redirect(w, r, opensocialPath, http.StatusSeeOther)
		return
	}
	if hasSession && did == sessionDID {
		o.continueWithSession(ctx, w, r, session, requestKey, did)
		return
	}
	redirect, state, providerStateKey, err := o.loginRouter.Authorize(ctx, did)
	if err != nil && usingRemembered {
		// The remembered account can't sign in anymore (e.g. it left its
		// org): forget it and fall back to asking who the user is.
		o.loginHint.clear(w)
		if err := session.Save(r, w); err != nil {
			o.metrics.authorizeErr(ctx, err, "save_cookie")
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
			return
		}
		http.Redirect(w, r, disambiguationPath, http.StatusSeeOther)
		return
	}
	if err != nil {
		o.metrics.authorizeErr(ctx, err, "begin_login")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to begin login: %w", err))
		return
	}
	if err := saveLoginHop(session, state, loginHop{
		RequestKey: requestKey, Subject: did, ProviderStateKey: providerStateKey,
	}); err != nil {
		o.metrics.authorizeErr(ctx, err, "bind_login")
		httpx.WriteServerError(ctx, w, err)
		return
	}
	if err := session.Save(r, w); err != nil {
		o.metrics.authorizeErr(ctx, err, "save_cookie")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return
	}
	// Redirect to the provider untouched: pdsoauth already put its own state
	// inside the request it pushed to the PDS, and appending ours would be both
	// ignored and ambiguous on the way back.
	http.Redirect(w, r, redirect, http.StatusSeeOther)
	o.metrics.authorizeSuccess(ctx)
}

func (o *OAuthServer) retrieveAuthorizeRequest(
	w http.ResponseWriter,
	r *http.Request,
	cookieSession *sessions.Session,
) (fosite.AuthorizeRequester, string) {
	ctx := r.Context()
	if r.FormValue("response_type") == "code" {
		// non-par authorize requests start with /oauth/authorize with a "code" response_type
		loginHint := r.URL.Query().Get("login_hint")
		if loginHint == "" {
			loginHint = r.URL.Query().Get("handle")
		}
		o.normalizeLoopbackRedirect(ctx, r.Form)
		did, err := o.resolveLoginHint(ctx, loginHint)
		if err != nil {
			httpx.WriteInvalidRequest(ctx, w, "failed to resolve login hint", err)
			return nil, ""
		}
		requester, err := o.provider.NewAuthorizeRequest(ctx, r)
		if err != nil {
			o.provider.WriteAuthorizeError(ctx, w, requester, err)
			return nil, ""
		}
		sess := newSession()
		sess.SetSubject(did.String())
		requester.SetSession(sess)
		// for non-par, create a fake PAR session to persist it
		uri := requester.GetID()
		if err := o.storage.CreatePARSession(ctx, uri, requester); err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save request session: %w", err))
			return nil, ""
		}
		cookieSession.Values[requestKeyCookie] = uri
	} else if r.FormValue("request_uri") != "" {
		cookieSession.Values[requestKeyCookie] = r.URL.Query().Get("request_uri")
	}
	requestKey := pendingRequestKey(cookieSession)
	if r.FormValue("disambiguation") != "" {
		did, err := o.resolveLoginHint(ctx, r.FormValue("disambiguation"))
		if err != nil {
			httpx.WriteInvalidRequest(ctx, w, "failed to resolve login hint", err)
			return nil, ""
		}
		if err := o.storage.UpdatePARSessionSubject(ctx, requestKey, did); err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to update PAR subject: %w", err))
			return nil, ""
		}
	}
	requester, err := o.storage.GetPARSession(ctx, requestKey)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to get request", err)
		return nil, ""
	}
	if r.FormValue("client_id") != "" {
		if r.FormValue("client_id") != requester.GetClient().GetID() {
			httpx.WriteInvalidRequest(ctx, w, "client_id mismatch", nil)
			return nil, ""
		}
	}
	return requester, requestKey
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
	if err := r.ParseForm(); err == nil {
		o.normalizeLoopbackRedirect(ctx, r.Form)
	}
	did, err := o.resolveLoginHint(ctx, r.FormValue("login_hint"))
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to resolve login hint", err)
		return
	}
	sess.SetSubject(did.String())
	req, err := o.provider.NewPushedAuthorizeRequest(ctx, r)
	if err != nil {
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	resp, err := o.provider.NewPushedAuthorizeResponse(ctx, req, sess)
	if err != nil {
		o.provider.WritePushedAuthorizeError(ctx, w, req, err)
		return
	}
	o.provider.WritePushedAuthorizeResponse(ctx, w, req, resp)
}

func (o *OAuthServer) resolveLoginHint(ctx context.Context, loginHint string) (syntax.DID, error) {
	if loginHint == "" {
		return "", nil
	}
	if atid, err := syntax.ParseAtIdentifier(loginHint); err == nil {
		id, err := o.directory.Lookup(ctx, atid)
		if err != nil {
			return "", fmt.Errorf("failed to lookup handle: %w", err)
		}
		return id.DID, nil
	}
	// A work email resolves (minting on first sight) to the identity
	// provisioned for it in its domain's org; see identity.EmailResolver.
	if email, err := emaildomain.ParseEmail(loginHint); err == nil && o.emailResolver != nil {
		id, err := o.emailResolver.ResolveEmailIdentity(ctx, email)
		if err != nil {
			return "", fmt.Errorf("failed to resolve email: %w", err)
		}
		return id.DID, nil
	}
	return "", nil
}

// HandleCallback processes the OAuth callback from the user's PDS.
//
// This handler completes the authorization flow by:
//  1. Retrieving the stored authorization request context from the cookie session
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
func (o *OAuthServer) HandleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	cookie, err := o.sessionStore.Get(r, sessionName)
	if err != nil {
		o.metrics.callbackErr(ctx, err, "get_cookie")
		httpx.WriteInvalidRequest(ctx, w, "failed to get cookie", err)
		return
	}

	// Resume the flow this callback's state belongs to, which may not be the
	// one request_key currently points at if a nested sign-in ran in between.
	hop, ok := takeLoginHop(cookie, r.URL.Query().Get("state"))
	if !ok {
		httpx.WriteInvalidRequest(ctx, w, "unknown or expired login state", nil)
		return
	}
	if hop.ReturnTo != "" {
		// A first-party sign-in: there is no authorization request to resume.
		o.finishSignIn(ctx, w, r, cookie, hop)
		return
	}
	requester, err := o.storage.GetPARSession(ctx, hop.RequestKey)
	if err != nil || requester.GetSession().GetSubject() != hop.Subject.String() {
		httpx.WriteInvalidRequest(ctx, w, "login no longer matches the authorization request", nil)
		return
	}
	if hop.Create != nil {
		// The creator signed in: create their group, and authorize this
		// request as the group through them.
		requester, ok = o.completeGroupCreate(ctx, w, r, cookie, hop)
		if !ok {
			return
		}
		o.tryStartUserSession(ctx, w, r, hop.GroupAuthorizer)
		o.continueToConsent(ctx, w, r, cookie, hop.RequestKey, requester, loginProof{
			RequestKey: hop.RequestKey,
			Subject:    syntax.DID(requester.GetSession().GetSubject()),
			Authorizer: hop.GroupAuthorizer,
		}, signedInWithProvider)
		return
	}
	did := hop.Subject
	proof := loginProof{RequestKey: hop.RequestKey, Subject: did}

	isGroupAccount, err := o.isGroupAccount(ctx, did)
	if err != nil {
		o.metrics.callbackErr(ctx, err, "check_group_account")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to check group account: %w", err))
		return
	}
	if isGroupAccount != (hop.GroupAuthorizer != "") {
		httpx.WriteInvalidRequest(
			ctx,
			w,
			"login type no longer matches the authorization request",
			nil,
		)
		return
	}
	if isGroupAccount {
		loginID, _, err := o.loginRouter.Pds.Exchange(ctx, r.URL.Query(), hop.ProviderStateKey)
		if err != nil {
			o.metrics.callbackErr(ctx, err, "complete_login")
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to complete login: %w", err))
			return
		}
		if loginID != hop.GroupAuthorizer.String() {
			httpx.WriteUnauthorized(ctx, w, "PDS authenticated a different account", nil)
			return
		}
		proof.Authorizer = hop.GroupAuthorizer
		if !o.requireGroupAuthorizer(ctx, w, did, proof.Authorizer) {
			return
		}
		// The session is the member's, who signed in, not the org's.
		o.tryStartUserSession(ctx, w, r, hop.GroupAuthorizer)
	} else if err := o.loginRouter.Exchange(ctx, did, r.URL.Query(), hop.ProviderStateKey); err != nil {
		o.metrics.callbackErr(ctx, err, "complete_login")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to complete login: %w", err))
		return
	} else {
		// The user just proved who they are: remember them for the next app.
		// Skipped for opensocial org logins above, whose subject is the org,
		// not the person (their own nested PDS login sets it for them).
		o.loginHint.set(ctx, w, o.directory, did)
		o.tryStartUserSession(ctx, w, r, did)
	}
	o.continueToConsent(ctx, w, r, cookie, hop.RequestKey, requester, proof, signedInWithProvider)
}

// finishSignIn completes a first-party sign-in hop: once the provider
// confirms hop.Subject, it remembers the login, starts the account's session
// and sends the browser to hop.ReturnTo. It never reads authorization
// requests or mints codes or tokens.
func (o *OAuthServer) finishSignIn(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	cookie *sessions.Session,
	hop loginHop,
) {
	// Checked when the hop was saved; checked again before redirecting.
	if !validReturnTo(hop.ReturnTo) {
		httpx.WriteInvalidRequest(ctx, w, "invalid return_to", nil)
		return
	}
	did := hop.Subject
	if err := o.loginRouter.Exchange(ctx, did, r.URL.Query(), hop.ProviderStateKey); err != nil {
		o.metrics.callbackErr(ctx, err, "complete_login")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to complete login: %w", err))
		return
	}
	// Sessions belong to people: fail closed if the account is a group.
	isGroup, err := o.isGroupAccount(ctx, did)
	if err != nil {
		o.metrics.callbackErr(ctx, err, "check_group_account")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to check group account: %w", err))
		return
	}
	if isGroup {
		httpx.WriteInvalidRequest(ctx, w, "sessions are for personal accounts", nil)
		return
	}
	o.loginHint.set(ctx, w, o.directory, did)
	if !o.startUserSession(ctx, w, r, did) {
		return
	}
	// Drops the hop takeLoginHop consumed.
	if err := cookie.Save(r, w); err != nil {
		o.metrics.callbackErr(ctx, err, "save_cookie")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return
	}
	// Not http.Redirect, which cleans the path (fragment included) and
	// could turn a validated value into another one.
	w.Header().Set("Location", hop.ReturnTo)
	w.WriteHeader(http.StatusSeeOther)
}

// tryStartUserSession starts a pear session for did, who just signed in to
// authorize a client. A failure is logged and the sign-in goes on without a
// session: the client's authorization does not depend on one.
func (o *OAuthServer) tryStartUserSession(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	did syntax.DID,
) {
	if err := o.userSessions.Start(ctx, w, r, did); err != nil {
		slog.WarnContext(ctx, "failed to start user session", "did", did, "err", err)
	}
}

// startUserSession starts a pear session for did, who just signed in to
// pear's own pages, where the session is the whole outcome. It returns false
// once it has written an error response.
func (o *OAuthServer) startUserSession(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	did syntax.DID,
) bool {
	if err := o.userSessions.Start(ctx, w, r, did); err != nil {
		o.metrics.callbackErr(ctx, err, "start_user_session")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to start session: %w", err))
		return false
	}
	return true
}

// signInSource is how the account in a loginProof proved who it is.
type signInSource int

const (
	// signedInWithProvider: the account just signed in with its login
	// provider.
	signedInWithProvider signInSource = iota
	// signedInWithSession: the browser's pear session stood in for the
	// provider login, with no step from the user.
	signedInWithSession
)

// continueToConsent sends the user on to approve the request proof signed in
// for. A request for no scopes, from a client that is not an MCP client, is
// finished at once instead, but only when source is signedInWithProvider: a
// session signs in with no step from the user, so without the consent page
// any site could learn who is visiting.
func (o *OAuthServer) continueToConsent(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	cookie *sessions.Session,
	requestKey string,
	requester fosite.AuthorizeRequester,
	proof loginProof,
	source signInSource,
) {
	// Nothing for the user to approve: finish the flow immediately instead of
	// bouncing through the consent page. An MCP client always asks for nothing
	// but chooses its connected servers there.
	_, isMCP := requester.GetClient().(*dynamicClient)
	if len(requester.GetRequestedScopes()) == 0 && !isMCP && source == signedInWithProvider {
		if err := cookie.Save(r, w); err != nil {
			o.metrics.callbackErr(ctx, err, "save_cookie")
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
			return
		}
		o.finishAuthorize(
			ctx, w, requestKey, requester, proof.Authorizer,
			o.issuerFor(requester.GetClient()), nil,
		)
		return
	}

	if !o.saveLoginProof(ctx, w, r, cookie, requestKey, proof) {
		return
	}
	http.Redirect(w, r, consentPath, http.StatusSeeOther)
	o.metrics.callbackSuccess()
}

// saveLoginProof stores proof and the request requestKey names in cookie and
// saves it, for the consent page to act on. It returns false once it has
// written an error response.
func (o *OAuthServer) saveLoginProof(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	cookie *sessions.Session,
	requestKey string,
	proof loginProof,
) bool {
	// Consent must use this request and the account just authenticated, not an
	// account provided in the consent URL or a later parallel sign-in.
	raw, err := json.Marshal(proof)
	if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return false
	}
	cookie.Values[requestKeyCookie] = requestKey
	cookie.Values[loginProofCookie] = string(raw)
	if err := cookie.Save(r, w); err != nil {
		o.metrics.callbackErr(ctx, err, "save_cookie")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return false
	}
	return true
}

// issuerFor returns the "iss" this server should identify itself as for an
// authorize response, which depends on which endpoint set the client
// belongs to: a client dynamically registered through the MCP endpoints
// (see HandleMCPRegister) gets the MCP issuer, everything else (atproto
// client-id metadata and JWT-bearer allow-listed clients) gets the atproto
// one. The two endpoint sets otherwise share this exact same authorize/token
// pipeline — see HandleCallback and HandleToken.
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
	if err := r.ParseForm(); err == nil {
		o.normalizeLoopbackRedirect(ctx, r.PostForm)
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

// pendingConsent is the authorization request a consent call acts on, and
// the sign-in that proved who may approve it.
type pendingConsent struct {
	requestKey string
	requester  fosite.AuthorizeRequester
	proof      loginProof
}

// loadPendingConsent finds the authorization request the request-key and
// login-proof cookies name, checking the sign-in still matches it. Otherwise
// it writes the error and returns false.
func (o *OAuthServer) loadPendingConsent(
	w http.ResponseWriter, r *http.Request,
) (pendingConsent, bool) {
	ctx := r.Context()
	session, err := o.sessionStore.Get(r, sessionName)
	if err != nil {
		o.metrics.callbackErr(ctx, err, "get_cookie")
		httpx.WriteInvalidRequest(ctx, w, "failed to get cookie", err)
		return pendingConsent{}, false
	}
	requestKey := pendingRequestKey(session)
	raw, _ := session.Values[loginProofCookie].(string)
	var proof loginProof
	if json.Unmarshal([]byte(raw), &proof) != nil || proof.RequestKey != requestKey ||
		proof.Subject == "" {
		httpx.WriteUnauthorized(ctx, w, "complete sign-in before approving access", nil)
		return pendingConsent{}, false
	}
	requester, err := o.storage.GetPARSession(ctx, requestKey)
	if err != nil || requester.GetSession().GetSubject() != proof.Subject.String() {
		httpx.WriteInvalidRequest(ctx, w, "login no longer matches the authorization request", nil)
		return pendingConsent{}, false
	}
	if proof.Authorizer != "" &&
		!o.requireGroupAuthorizer(ctx, w, proof.Subject, proof.Authorizer) {
		return pendingConsent{}, false
	}
	return pendingConsent{requestKey: requestKey, requester: requester, proof: proof}, true
}

// HandleConsent serves the pending authorization request's details on GET
// and processes the user's approval of the requested OAuth scopes on POST.
// Both retrieve the stored authorization request via the request_key held in
// the session cookie (the same one set by HandleAuthorize). The POST
// additionally:
//  1. Grants all requested scopes
//  2. Creates and writes the OAuth authorization response, redirecting the
//     user agent back to the client application with an authorization code.
//
// For an MCP client, the GET also names the org and lists the user's
// connected servers there, and the POST carries the mcp_* scopes the user
// chose as repeated "scope" form fields (see chosenMCPScopes); none chosen
// grants none.
func (o *OAuthServer) HandleConsent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if o.refuseCrossOrigin(w, r) {
		return
	}

	pending, ok := o.loadPendingConsent(w, r)
	if !ok {
		return
	}
	requester, proof := pending.requester, pending.proof
	scopes, ok := o.grantableScopes(
		ctx, w, proof.Subject, proof.Authorizer, requester.GetRequestedScopes(),
	)
	if !ok {
		return
	}
	_, isMCP := requester.GetClient().(*dynamicClient)
	if r.Method == http.MethodGet {
		c, _ := requester.GetClient().(clientDisplay)
		described, spaceTypes := scope.Describe(scopes)
		body := map[string]any{
			"scopes":     scopes,
			"described":  described,
			"spaceTypes": spaceTypes,
			"clientId":   requester.GetClient().GetID(),
			"clientName": c.displayName(),
			"clientUri":  c.displayURI(),
			"logoUri":    c.logoURI(),
			"tosUri":     c.tosURI(),
			"policyUri":  c.policyURI(),
		}
		if isMCP {
			details, err := o.mcpConsentDetails(ctx, pending)
			if err != nil {
				httpx.WriteServerError(ctx, w, err)
				return
			}
			maps.Copy(body, details)
		}
		httpx.WriteJSON(ctx, w, http.StatusOK, body)
		return
	}
	var chosen []string
	if isMCP {
		if err := r.ParseForm(); err != nil {
			httpx.WriteInvalidRequest(ctx, w, "invalid consent form", err)
			return
		}
		var err error
		chosen, err = o.chosenMCPScopes(ctx, pending, r.PostForm["scope"])
		if errors.Is(err, errInvalidMCPConsent) {
			httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
			return
		}
		if err != nil {
			httpx.WriteServerError(ctx, w, err)
			return
		}
	}
	o.finishAuthorize(
		ctx, w, pending.requestKey, requester, proof.Authorizer,
		o.issuerFor(requester.GetClient()), chosen,
	)
}

// finishAuthorize grants the requester's requested scopes, or for an MCP
// client the scopes of its org and the mcp_* scopes chosen at consent (see
// mcpScopes) along with the org endpoint
// HandleMCPAuthorize granted as the audience, and writes the fosite authorize
// response, redirecting the user agent back to the client application with
// an authorization code. It deletes the underlying PAR
// session, since the authorization request is now complete. issuer is the
// "iss" parameter added to the response (RFC 9207): the atproto endpoints
// pass o.issuer, the MCP endpoints o.MCPIssuer().
func (o *OAuthServer) finishAuthorize(
	ctx context.Context,
	w http.ResponseWriter,
	requestKey string,
	requester fosite.AuthorizeRequester,
	authorizer syntax.DID,
	issuer string,
	chosenMCP []string,
) {
	scopes, ok := o.grantableScopes(
		ctx, w, syntax.DID(requester.GetSession().GetSubject()), authorizer,
		requester.GetRequestedScopes(),
	)
	if !ok {
		return
	}
	audience := []string(requester.GetGrantedAudience())
	if _, ok := requester.GetClient().(*dynamicClient); ok {
		// An MCP client's token is bound to the org its request named.
		org, err := o.mcpOrgOf(audience)
		if err != nil {
			o.metrics.callbackErr(ctx, err, "mcp_org")
			httpx.WriteServerError(ctx, w, fmt.Errorf("MCP request has no org: %w", err))
			return
		}
		scopes = mcpScopes(org, chosenMCP)
	}
	if err := o.storage.DeletePARSession(ctx, requestKey); err != nil {
		o.metrics.callbackErr(ctx, err, "delete_request")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to delete request: %w", err))
		return
	}

	did, err := syntax.ParseDID(requester.GetSession().GetSubject())
	if err != nil {
		o.metrics.callbackErr(ctx, err, "parse_did")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to parse stored subject: %w", err))
		return
	}

	for _, scope := range scopes {
		requester.GrantScope(scope)
	}

	resp, err := o.provider.NewAuthorizeResponse(ctx, requester, &session{
		Subject:    did.String(),
		Authorizer: authorizer.String(),
		ClientID:   requester.GetClient().GetID(),
		Scopes:     scopes,
		Audience:   audience,
	})
	if err != nil {
		o.metrics.callbackErr(ctx, err, fositeErrReason(err))
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to create response: %w", err))
		return
	}
	resp.AddParameter("iss", issuer)
	o.provider.WriteAuthorizeResponse(ctx, w, requester, resp)
	o.metrics.callbackSuccess()
}

func logError(ctx context.Context, err error) {
	if rfcErr, ok := errors.AsType[*fosite.RFC6749Error](err); ok {
		slog.ErrorContext(
			ctx, "token access error",
			"err", err,
			"error_field", rfcErr.ErrorField,
			"hint", rfcErr.HintField,
			"debug", rfcErr.DebugField,
		)
	} else {
		slog.ErrorContext(ctx, "token access error", "err", err)
	}
}

var (
	_ authn.Method   = (*OAuthServer)(nil)
	_ authn.Verifier = (*OAuthServer)(nil)
)

func (o *OAuthServer) CanHandle(r *http.Request) bool {
	token, err := jwt.ParseSigned(tokenFromRequest(r))
	if err == nil && token.Headers[0].ExtraHeaders["typ"] == "oauth+JWT" {
		return true
	}
	return r.Header.Get("Habitat-Auth-Method") == "oauth"
}

// Validate validates the given token and writes an error response to w if validation fails
func (o *OAuthServer) Validate(
	w http.ResponseWriter,
	r *http.Request,
	scopes ...string,
) (*authn.CredentialInfo, bool) {
	ctx := r.Context()
	token := tokenFromRequest(r)
	credInfo, ok, err := o.ValidateRaw(ctx, token, scopes...)
	if err == nil && ok {
		err = o.refuseMCPAudience(credInfo)
	}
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
	return o.verifyToken(r.Context(), tokenFromRequest(r))
}

// verifyToken verifies an access token and names who it identifies, for
// [OAuthServer.Authenticate]. The MCP endpoint uses
// [OAuthServer.VerifyMCPToken] instead.
func (o *OAuthServer) verifyToken(ctx context.Context, token string) (authn.Caller, error) {
	cred, _, err := o.ValidateRaw(ctx, token)
	if err == nil {
		err = o.refuseMCPAudience(cred)
	}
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

// refuseMCPAudience returns an error if cred was issued to an MCP client, so
// its audience is an org's MCP endpoint. Such a token is scoped to what its
// holder chose at consent for that endpoint, and the XRPC API does not enforce
// those per-server and per-tool grants (network.habitat.mcp.search, for one,
// searches every connected server), so it is refused there.
func (o *OAuthServer) refuseMCPAudience(cred *authn.CredentialInfo) error {
	prefix := o.mcpResource() + "/"
	for _, aud := range cred.Audience {
		if strings.HasPrefix(aud, prefix) {
			return errors.New("token is for the MCP endpoint, not the API")
		}
	}
	return nil
}

// WithAccess sets the access rules the callers of VerifyMCPToken's sessions
// are checked against: the same [authn.Access] the XRPC authenticator binds
// its callers to.
func WithAccess(access *authn.Access) utils.Opt[OAuthServer] {
	return func(o *OAuthServer) { o.access = access }
}

// VerifyMCPToken verifies an access token presented to an org's MCP endpoint
// and returns its session:
//
//   - a group session, from any client, is bound to its group and uses the
//     connected servers of the member who authorized it; one issued to an MCP
//     client must have its group as its audience's org;
//   - any other token issued to an MCP client is bound to the org of its
//     audience and acts as its subject;
//   - a person's own session from any other client is bound to no org.
//
// Every session's caller is held to the token's scopes. A token that fails
// verification, and one issued to an MCP client with no org audience (from a
// grant made before tokens were bound to an org), returns an error wrapping
// [authn.ErrInvalidToken], so the client authorizes afresh.
func (o *OAuthServer) VerifyMCPToken(ctx context.Context, token string) (authn.MCPSession, error) {
	cred, clientID, err := o.introspect(ctx, token)
	if err != nil {
		return authn.MCPSession{}, fmt.Errorf("%w: %w", authn.ErrInvalidToken, err)
	}
	return o.mcpSession(ctx, cred, clientID)
}

// mcpSession is the MCP session of cred, a verified access token issued to
// clientID.
func (o *OAuthServer) mcpSession(
	ctx context.Context, cred *authn.CredentialInfo, clientID string,
) (authn.MCPSession, error) {
	scopes := scope.Granted(cred.Scopes, cred.Subject)
	session := authn.MCPSession{
		Actor:    cred.Subject,
		Grant:    scope.GrantedMCP(cred.Scopes),
		Scopes:   cred.Scopes,
		ClientID: authn.ClientID(clientID),
	}
	org, audienceErr := o.mcpOrgOf(cred.Audience)
	if cred.Authorizer != "" {
		// A group session, from any client, is bound to its group. An MCP
		// client's must also have been granted for that group's endpoint.
		if audienceErr == nil && org != cred.Subject {
			return authn.MCPSession{}, fmt.Errorf(
				"%w: the group session's audience names another org", authn.ErrInvalidToken,
			)
		}
		session.Actor = cred.Authorizer
		session.Org = cred.Subject
		session.Caller = o.access.GroupSession(cred.Subject, cred.Authorizer, scopes)
		return session, nil
	}
	if audienceErr == nil {
		session.Org = org
		session.Caller = o.access.ScopedAccount(cred.Subject, scopes)
		return session, nil
	}
	// Only a client registered through MCP dynamic registration is granted an
	// org audience, so one of its tokens without one predates org binding.
	registered, err := o.storage.isRegisteredClient(ctx, clientID)
	if err != nil {
		return authn.MCPSession{}, fmt.Errorf("look up the token's client: %w", err)
	}
	if registered {
		return authn.MCPSession{}, fmt.Errorf(
			"%w: the MCP client's token is bound to no org", authn.ErrInvalidToken,
		)
	}
	session.Caller = o.access.ScopedAccount(cred.Subject, scopes)
	return session, nil
}

func tokenFromRequest(r *http.Request) string {
	// The token may arrive under the Bearer or (from atproto clients) the DPoP
	// auth scheme. Strip either prefix before parsing, and fall back to the
	// Habitat-Auth-Method header if the token isn't a parseable oauth+JWT.
	tokenStr := r.Header.Get("Authorization")
	tokenStr = strings.TrimPrefix(tokenStr, "Bearer ")
	tokenStr = strings.TrimPrefix(tokenStr, "DPoP ")
	return tokenStr
}

// ValidateRaw validates the given token and writes an error response to w if validation fails
func (o *OAuthServer) ValidateRaw(
	ctx context.Context,
	token string,
	scopes ...string,
) (*authn.CredentialInfo, bool, error) {
	credInfo, _, err := o.introspect(ctx, token, scopes...)
	if err != nil {
		return nil, false, err
	}
	return credInfo, true, nil
}

// introspect verifies token, holding scopes, and returns what it grants and
// the ID of the client it was issued to, empty for a token that names none
// (one issued through the JWT bearer grant, or before tokens named their
// client).
func (o *OAuthServer) introspect(
	ctx context.Context,
	token string,
	scopes ...string,
) (*authn.CredentialInfo, string, error) {
	_, ar, err := o.provider.IntrospectToken(
		ctx,
		token,
		fosite.AccessToken,
		newSession(),
		scopes...,
	)
	if err != nil {
		return nil, "", fmt.Errorf("invalid or expired token: %w", err)
	}
	// Get the DID from the session subject (stored in JWT)
	session := ar.GetSession().(*oauth2.JWTSession)
	if session.JWTClaims == nil {
		return nil, "", fmt.Errorf("JWT claims not found")
	}

	did := session.JWTClaims.Subject
	if did == "" {
		return nil, "", fmt.Errorf("DID not found in JWT")
	}

	authorizer, _ := session.JWTClaims.Extra[authorizerClaim].(string)
	audience, err := tokenAudience(token)
	if err != nil {
		return nil, "", err
	}
	credInfo := &authn.CredentialInfo{
		Subject:    syntax.DID(did),
		Method:     authn.ValidatorMethodOAuth,
		ExpiresAt:  session.GetExpiresAt(fosite.AccessToken),
		Scopes:     []string(ar.GetGrantedScopes()),
		Audience:   audience,
		Authorizer: syntax.DID(authorizer),
	}
	var clientID string
	if client := ar.GetClient(); client != nil {
		clientID = client.GetID()
	}
	return credInfo, clientID, nil
}

// tokenAudience reads the "aud" claim of an access token fosite already
// verified. fosite's own introspection loses it: JWTClaims.FromMapClaims only
// reads a string or []string, and a decoded JSON array is neither.
func tokenAudience(token string) ([]string, error) {
	parsed, err := jwt.ParseSigned(token)
	if err != nil {
		return nil, fmt.Errorf("parse token: %w", err)
	}
	var claims jwt.Claims
	if err := parsed.UnsafeClaimsWithoutVerification(&claims); err != nil {
		return nil, fmt.Errorf("read token claims: %w", err)
	}
	return claims.Audience, nil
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

func (o *OAuthServer) ListConnectedApps(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	credInfo, ok := o.Validate(w, r)
	if !ok {
		return
	}

	var rows []ConnectedApp
	err := o.storage.db.WithContext(ctx).
		Where("subject = ?", credInfo.Subject).
		Find(&rows).Error
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to list connected apps: %w", err))
		return
	}

	var output habitat.NetworkHabitatListConnectedAppsOutput
	output.Apps = make([]habitat.NetworkHabitatListConnectedAppsApp, 0, len(rows))
	for _, row := range rows {
		fositeClient, err := o.storage.GetClient(ctx, row.ClientID)
		if err != nil {
			slog.WarnContext(
				ctx,
				"failed to fetch client metadata",
				"err",
				err,
				"clientID",
				row.ClientID,
			)
			continue
		}

		c, _ := fositeClient.(clientDisplay)
		output.Apps = append(output.Apps, habitat.NetworkHabitatListConnectedAppsApp{
			ClientID:  row.ClientID,
			ClientUri: c.displayURI(),
			LastUsed:  row.UpdatedAt.Format(time.RFC3339Nano),
			Name:      c.displayName(),
			LogoUri:   c.logoURI(),
		})
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, output)
}

func (o *OAuthServer) HandleOpensocial(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if o.refuseCrossOrigin(w, r) {
		return
	}
	session, err := o.sessionStore.Get(r, sessionName)
	if err != nil {
		o.metrics.callbackErr(ctx, err, "get_cookie")
		httpx.WriteInvalidRequest(ctx, w, "failed to get cookie", err)
		return
	}
	requestKey := pendingRequestKey(session)
	requester, err := o.storage.GetPARSession(ctx, requestKey)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "unknown or expired authorization request", nil)
		return
	}
	orgDID := syntax.DID(requester.GetSession().GetSubject())
	if r.Method == http.MethodGet {
		profile, err := o.groups.About(ctx, orgDID)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("failed to get profile: %w", err))
			return
		}

		c, _ := requester.GetClient().(clientDisplay)
		hint := loadSignInHint(session)
		httpx.WriteJSON(ctx, w, http.StatusOK, map[string]any{
			"orgProfile":  profile,
			"clientName":  c.displayName(),
			"clientUri":   c.displayURI(),
			"logoUri":     c.logoURI(),
			"member":      hint.Display,
			"memberFixed": hint.Fixed,
		})

		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	// The client named the member signing in: that's who signs in.
	memberID := loadSignInHint(session).DID
	if memberID == "" {
		memberID, err = o.resolveLoginHint(ctx, r.FormValue("handle"))
		if err != nil {
			httpx.WriteInvalidRequest(ctx, w, "failed to resolve handle", err)
			return
		}
	}
	if !o.requireGroupAuthorizer(ctx, w, orgDID, memberID) {
		return
	}
	// The member's own session stands in for their provider login.
	stillSignedIn := func(ctx context.Context, did syntax.DID) (bool, error) {
		return o.loginRouter.Pds.SignedIn(ctx, did.String())
	}
	if o.sessionAs(ctx, w, r, requester, memberID, stillSignedIn) {
		o.continueToConsent(ctx, w, r, session, requestKey, requester, loginProof{
			RequestKey: requestKey,
			Subject:    orgDID,
			Authorizer: memberID,
		}, signedInWithSession)
		return
	}
	redirectURL, state, providerStateKey, err := o.loginRouter.Pds.Authorize(ctx, memberID.String())
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to get authorize url: %w", err))
		return
	}
	if err := saveLoginHop(session, state, loginHop{
		RequestKey:       requestKey,
		Subject:          orgDID,
		GroupAuthorizer:  memberID,
		ProviderStateKey: providerStateKey,
	}); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	if err := session.Save(r, w); err != nil {
		o.metrics.callbackErr(ctx, err, "save_cookie")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return
	}

	http.Redirect(w, r, redirectURL, http.StatusSeeOther)
}

func (o *OAuthServer) requireGroupAuthorizer(
	ctx context.Context,
	w http.ResponseWriter,
	group, authorizer syntax.DID,
) bool {
	if authorizer == "" {
		httpx.WriteUnauthorized(ctx, w, "sign in with an admin account", nil)
		return false
	}
	if o.groups == nil {
		httpx.WriteUnauthorized(ctx, w, "not a group", nil)
		return false
	}
	member, err := o.groups.IsMember(ctx, group, authorizer)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to check membership: %w", err))
		return false
	}
	if !member {
		httpx.WriteUnauthorized(ctx, w, "not a member of this group", nil)
	}
	return member
}
