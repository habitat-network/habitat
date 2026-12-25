package oauthserver

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v3"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/ory/fosite"
	"github.com/ory/fosite/handler/oauth2"
	"github.com/ory/fosite/handler/pkce"
	"github.com/ory/fosite/handler/rfc7523"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"gorm.io/gorm"
)

// tracer's spans never hold the signature of a code or refresh token, nor a
// request ID, which can be one. fosite looks a token up by its signature before
// it checks the rest, so the signature of a used one is enough to end its session.
var tracer = otel.Tracer("github.com/habitat-network/habitat/internal/oauthserver")

type store struct {
	db                       *gorm.DB
	approvedJwtBearerClients ApprovedClientStore
	clientMeta               *clientmetadata.Resolver
	// kv holds pushed authorization requests, authorization codes and refresh
	// tokens, and the markers of those that were used, of used assertions, and of
	// the sessions that were revoked. It must already be namespaced.
	kv keyval.Store
	// mcpResource is the MCP server's base URL, the audience a refresh token
	// issued before audiences were stored may gain.
	mcpResource string
	lifespans   tokenLifespans
	// now is the clock that tells a refresh token's reuse from two uses at once.
	now func() time.Time
}

// tokenLifespans is how long the codes and refresh tokens fosite issues last.
type tokenLifespans interface {
	fosite.AuthorizeCodeLifespanProvider
	fosite.RefreshTokenLifespanProvider
}

// pushedRequest is a pushed authorization request. It is kept as the form that
// was validated, which opening it validates again.
type pushedRequest struct {
	// Form is nil in a record from before forms were stored, which counts as
	// expired.
	Form url.Values `json:"form"`
}

// The keys below separate the kinds of entry in the OAuth server's keyval
// namespace. Browsers and clients name entries of each kind, so none may be
// reachable by the name of another.

// requestEntryKey is the entry of the request pushed as requestURI.
func requestEntryKey(requestURI string) string { return "request/" + requestURI }

// codeKey is the entry of the authorization code with signature.
func codeKey(signature string) string { return "code/" + signature }

// refreshKey is the entry of the refresh token with signature.
func refreshKey(signature string) string { return "refresh/" + signature }

// usedCodeKey and usedRefreshKey are the markers of the used code and of the
// used refresh token with signature.
func usedCodeKey(signature string) string    { return "code-used/" + signature }
func usedRefreshKey(signature string) string { return "refresh-used/" + signature }

// revokedKey is the marker of a session that was revoked: every refresh token
// with requestID.
func revokedKey(requestID string) string { return "revoked/" + requestID }

// assertionKey is the marker of the used assertion that issuer named jti. Only
// an issuer's own names must differ, and they can be of any length. An issuer
// is a URL, so it has no newline.
func assertionKey(issuer, jti string) string {
	sum := sha256.Sum256([]byte(issuer + "\n" + jti))
	return "jti/" + hex.EncodeToString(sum[:])
}

// markerSlack is how much longer a marker lasts than what it refuses. A refresh
// in progress when its session is revoked may store its token a little later.
const markerSlack = time.Hour

// RegisteredClient is an OAuth client registered through RFC 7591 dynamic
// client registration (the MCP endpoints; see HandleMCPRegister). Clients
// authenticated via an atproto client-id metadata document are never stored
// here — they're resolved live by GetClient instead.
type RegisteredClient struct {
	ClientID     string `gorm:"primaryKey"`
	ClientName   string
	RedirectURIs []byte // JSON []string
	GrantTypes   []byte // JSON []string
	CreatedAt    time.Time
}

func newStore(
	db *gorm.DB,
	approvedJwtBearerClients ApprovedClientStore,
	clientMeta *clientmetadata.Resolver,
	kv keyval.Store,
	lifespans tokenLifespans,
) (*store, error) {
	return &store{
		db:                       db,
		approvedJwtBearerClients: approvedJwtBearerClients,
		clientMeta:               clientMeta,
		kv:                       kv,
		lifespans:                lifespans,
		now:                      time.Now,
	}, nil
}

var (
	_ fosite.Storage                = (*store)(nil)
	_ fosite.PARStorage             = (*store)(nil)
	_ oauth2.CoreStorage            = (*store)(nil)
	_ oauth2.TokenRevocationStorage = (*store)(nil)
	_ pkce.PKCERequestStorage       = (*store)(nil)
	_ rfc7523.RFC7523KeyStorage     = (*store)(nil)
)

// parSessionTTL bounds how long a client may take to send a browser to the
// request it pushed.
const parSessionTTL = 10 * time.Minute

// CreatePARSession implements fosite.PARStorage.
func (s *store) CreatePARSession(
	ctx context.Context,
	requestURI string,
	request fosite.AuthorizeRequester,
) error {
	return s.kv.Put(ctx, requestEntryKey(requestURI),
		pushedRequest{Form: replayable(request.GetRequestForm())}, parSessionTTL)
}

// GetPARSession implements fosite.PARStorage. The request it returns has only
// its client and its form.
func (s *store) GetPARSession(
	ctx context.Context,
	requestURI string,
) (fosite.AuthorizeRequester, error) {
	var r pushedRequest
	if err := s.kv.Get(ctx, requestEntryKey(requestURI), &r); err != nil {
		return nil, errors.Join(fosite.ErrNotFound, err)
	}
	if r.Form == nil {
		return nil, errors.Join(fosite.ErrNotFound, keyval.ErrNotFound)
	}
	client, err := s.GetClient(ctx, r.Form.Get("client_id"))
	if err != nil {
		return nil, errors.Join(fosite.ErrNotFound, err)
	}
	request := fosite.NewAuthorizeRequest()
	request.Client, request.Form = client, r.Form
	return request, nil
}

// DeletePARSession implements fosite.PARStorage. Deleting a session that is
// already gone is not an error.
func (s *store) DeletePARSession(ctx context.Context, requestURI string) error {
	return ignoreNotFound(s.kv.Delete(ctx, requestEntryKey(requestURI)))
}

// ignoreNotFound treats an absent entry as already deleted.
func ignoreNotFound(err error) error {
	if errors.Is(err, keyval.ErrNotFound) {
		return nil
	}
	return err
}

// ClientAssertionJWTValid implements fosite.Storage. fosite doesn't say here
// which client named its assertion jti, and another may have chosen the same.
// authenticateClient refuses used ones instead.
func (s *store) ClientAssertionJWTValid(ctx context.Context, jti string) error {
	return nil
}

// GetClient implements fosite.Storage. It first checks for a dynamically
// registered client (RFC 7591, used by the MCP endpoints), then falls back to
// resolving id as an atproto client-id metadata document URL.
func (s *store) GetClient(ctx context.Context, id string) (fosite.Client, error) {
	c, err := s.findClient(ctx, id)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// findClient is GetClient with the client's own type.
func (s *store) findClient(ctx context.Context, id string) (*client, error) {
	ctx, span := tracer.Start(ctx, "GetClient")
	defer span.End()
	span.SetAttributes(attribute.String("client_id", id))

	var row RegisteredClient
	err := s.db.WithContext(ctx).First(&row, "client_id = ?", id).Error
	switch {
	case err == nil:
		return clientFromRow(&row)
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return nil, err
	}

	metadata, err := s.clientMeta.FetchMetadata(ctx, id)
	if err != nil {
		return nil, err
	}
	return clientFromMetadata(metadata), nil
}

// createRegisteredClient persists a client registered through RFC 7591
// dynamic client registration.
func (s *store) createRegisteredClient(ctx context.Context, c *RegisteredClient) error {
	return s.db.WithContext(ctx).Create(c).Error
}

// GetPublicKey implements rfc7523.RFC7523KeyStorage. issuer is the "iss"
// claim of the JWT bearer assertion, expected to be a client ID (client
// metadata URL) present in the hardcoded jwtBearerAllowedClients allow-list.
func (s *store) GetPublicKey(
	ctx context.Context,
	issuer string,
	subject string,
	keyID string,
) (*jose.JSONWebKey, error) {
	keys, err := s.GetPublicKeys(ctx, issuer, subject)
	if err != nil {
		return nil, err
	}
	for _, key := range keys.Keys {
		if key.KeyID == keyID {
			return &key, nil
		}
	}
	return nil, fosite.ErrNotFound
}

// GetPublicKeys implements rfc7523.RFC7523KeyStorage.
func (s *store) GetPublicKeys(
	ctx context.Context,
	issuer string,
	_ string,
) (*jose.JSONWebKeySet, error) {
	if !s.approvedJwtBearerClients.IsApprovedClient(issuer) {
		return nil, fosite.ErrNotFound
	}
	metadata, err := s.clientMeta.FetchMetadata(ctx, issuer)
	if err != nil {
		return nil, err
	}
	if metadata.JWKS == nil || len(metadata.JWKS.Keys) == 0 {
		return nil, fosite.ErrNotFound
	}
	var keys []jose.JSONWebKey
	for _, key := range metadata.JWKS.Keys {
		if key.KeyID == nil {
			continue
		}
		converted, err := clientmetadata.ConvertJWK(key)
		if err != nil {
			continue
		}
		keys = append(keys, *converted)
	}
	if len(keys) == 0 {
		return nil, fosite.ErrNotFound
	}
	return &jose.JSONWebKeySet{
		Keys: keys,
	}, nil
}

// GetPublicKeyScopes implements rfc7523.RFC7523KeyStorage.
func (s *store) GetPublicKeyScopes(
	ctx context.Context,
	issuer string,
	_ string,
	_ string,
) ([]string, error) {
	if !s.approvedJwtBearerClients.IsApprovedClient(issuer) {
		return nil, fosite.ErrNotFound
	}
	cl, err := s.GetClient(ctx, issuer)
	if err != nil {
		return nil, err
	}
	return cl.GetScopes(), nil
}

// IsJWTUsed implements rfc7523.RFC7523KeyStorage. fosite doesn't say here whose
// assertion it is. claimBearer refuses used ones instead.
func (s *store) IsJWTUsed(ctx context.Context, jti string) (bool, error) {
	return false, nil
}

// MarkJWTUsedForTime implements rfc7523.RFC7523KeyStorage. claimBearer does it.
func (s *store) MarkJWTUsedForTime(ctx context.Context, jti string, exp time.Time) error {
	return nil
}

// SetClientAssertionJWT implements fosite.Storage. fosite calls it before it has
// checked who the assertion is meant for. authenticateClient does it instead.
func (s *store) SetClientAssertionJWT(ctx context.Context, jti string, exp time.Time) error {
	return nil
}

// CreateAuthorizeCodeSession implements oauth2.CoreStorage.
func (s *store) CreateAuthorizeCodeSession(
	ctx context.Context,
	signature string,
	requester fosite.Requester,
) (err error) {
	ctx, span := tracer.Start(ctx, "CreateAuthorizeCodeSession")
	defer span.End()
	return s.putGrant(ctx, codeKey(signature), grantFrom(requester, fosite.AuthorizeCode))
}

// GetAuthorizeCodeSession implements oauth2.CoreStorage.
func (s *store) GetAuthorizeCodeSession(
	ctx context.Context,
	signature string,
	_ fosite.Session,
) (request fosite.Requester, err error) {
	ctx, span := tracer.Start(ctx, "GetAuthorizeCodeSession")
	defer span.End()

	g, err := s.readGrant(ctx, codeKey, signature)
	if err != nil {
		return nil, err
	}
	used, err := s.isMarked(ctx, usedCodeKey(signature))
	if err != nil {
		return nil, err
	}
	if used {
		slog.WarnContext(ctx, "authorization code used again, or by two requests at once",
			"client_id", g.ClientID)
		return reusedRequest(g.RequestID, g.ClientID), fosite.ErrInvalidatedAuthorizeCode
	}
	client, err := s.findClient(ctx, g.ClientID)
	if err != nil {
		return nil, err
	}
	r := g.request(client, s.mcpResource)
	r.GetSession().SetExpiresAt(fosite.AuthorizeCode, g.ExpiresAt)
	return r, nil
}

// putGrant stores g at key until it expires.
func (s *store) putGrant(ctx context.Context, key string, g grant) error {
	return s.kv.Put(ctx, key, g, time.Until(g.ExpiresAt))
}

// readGrant returns the grant of the code or refresh token with signature,
// which keyOf gives the key of. The error is fosite.ErrNotFound only if there is
// none. Any other means that it can't be read now, which must not look to the
// client like a bad code or token.
func (s *store) readGrant(
	ctx context.Context, keyOf func(signature string) string, signature string,
) (grant, error) {
	var g grant
	if err := s.kv.Get(ctx, keyOf(signature), &g); err != nil {
		return grant{}, orNotFound(err)
	}
	// Two uses at once of a record without an ID must agree on one, or reuse
	// could revoke the session of the one that lost.
	g.RequestID = cmp.Or(g.RequestID, signature)
	return g, nil
}

// orNotFound makes the store's error for an absent entry fosite's.
func orNotFound(err error) error {
	if errors.Is(err, keyval.ErrNotFound) {
		return errors.Join(fosite.ErrNotFound, err)
	}
	return err
}

// isMarked reports whether there is a marker at key.
func (s *store) isMarked(ctx context.Context, key string) (bool, error) {
	var at time.Time
	err := s.kv.Get(ctx, key, &at)
	if errors.Is(err, keyval.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// reusedRequest is what fosite needs of the request behind a used code or
// refresh token to revoke its session.
func reusedRequest(requestID, clientID string) fosite.Requester {
	return &fosite.Request{ID: requestID, Client: &fosite.DefaultClient{ID: clientID}}
}

// InvalidateAuthorizeCodeSession implements oauth2.CoreStorage. The code's
// grant stays, since a second use needs its ID to revoke the session. Of two
// uses at once, the one that loses gets fosite.ErrInvalidatedAuthorizeCode.
func (s *store) InvalidateAuthorizeCodeSession(ctx context.Context, signature string) (err error) {
	err = s.kv.PutIfAbsent(
		ctx, usedCodeKey(signature), s.now(), s.lifespans.GetAuthorizeCodeLifespan(ctx)+markerSlack,
	)
	if errors.Is(err, keyval.ErrAlreadyExists) {
		return fosite.ErrInvalidatedAuthorizeCode
	}
	return err
}

// CreatePKCERequestSession implements pkce.PKCERequestStorage. The challenge is
// already in the code's grant (see SanitationWhiteList in NewOAuthServer).
func (s *store) CreatePKCERequestSession(
	_ context.Context,
	_ string,
	_ fosite.Requester,
) error {
	return nil
}

// DeletePKCERequestSession implements pkce.PKCERequestStorage. The challenge
// goes with the code's grant, when it expires.
func (s *store) DeletePKCERequestSession(ctx context.Context, signature string) error {
	return nil
}

// GetPKCERequestSession implements pkce.PKCERequestStorage. The client is
// populated because pkce.validateNoPKCE calls IsPublic() on it.
func (s *store) GetPKCERequestSession(
	ctx context.Context,
	signature string,
	_ fosite.Session,
) (fosite.Requester, error) {
	g, err := s.readGrant(ctx, codeKey, signature)
	if err != nil {
		return nil, err
	}
	client, err := s.findClient(ctx, g.ClientID)
	if err != nil {
		return nil, err
	}
	return &fosite.Request{Client: client, Form: g.pkceForm()}, nil
}

// CreateAccessTokenSession implements oauth2.CoreStorage.
func (s *store) CreateAccessTokenSession(
	_ context.Context,
	_ string,
	_ fosite.Requester,
) (err error) {
	return nil
}

// GetAccessTokenSession implements oauth2.CoreStorage.
func (s *store) GetAccessTokenSession(
	ctx context.Context,
	signature string,
	session fosite.Session,
) (fosite.Requester, error) {
	return &fosite.Request{Session: session}, nil
}

// DeleteAccessTokenSession implements oauth2.CoreStorage.
func (s *store) DeleteAccessTokenSession(_ context.Context, _ string) error {
	return nil
}

// RevokeAccessToken implements oauth2.TokenRevocationStorage. Access tokens
// aren't stored, so they last until they expire, which is soon.
func (s *store) RevokeAccessToken(_ context.Context, _ string) error {
	return nil
}

// CreateRefreshTokenSession implements oauth2.CoreStorage.
func (s *store) CreateRefreshTokenSession(
	ctx context.Context,
	signature string,
	_ string,
	request fosite.Requester,
) error {
	ctx, span := tracer.Start(ctx, "CreateRefreshTokenSession")
	defer span.End()
	span.SetAttributes(attribute.String("client_id", request.GetClient().GetID()))

	return s.putGrant(ctx, refreshKey(signature), grantFrom(request, fosite.RefreshToken))
}

// DeleteRefreshTokenSession implements oauth2.CoreStorage. fosite calls it before
// RevokeRefreshToken, which it leaves out if this fails.
func (s *store) DeleteRefreshTokenSession(ctx context.Context, signature string) error {
	ctx, span := tracer.Start(ctx, "DeleteRefreshTokenSession")
	defer span.End()
	ctx, cancel := detached(ctx)
	defer cancel()
	return ignoreNotFound(s.kv.Delete(ctx, refreshKey(signature)))
}

// GetRefreshTokenSession implements oauth2.CoreStorage. For a token that was
// used, the error is fosite.ErrInactiveToken, which makes fosite revoke its
// session, unless that was so recently that it may be the same app.
func (s *store) GetRefreshTokenSession(
	ctx context.Context,
	signature string,
	_ fosite.Session,
) (fosite.Requester, error) {
	ctx, span := tracer.Start(ctx, "GetRefreshTokenSession")
	defer span.End()

	g, err := s.readGrant(ctx, refreshKey, signature)
	if errors.Is(err, fosite.ErrNotFound) {
		return s.usedRefreshToken(ctx, signature)
	}
	if err != nil {
		return nil, err
	}
	revoked, err := s.isMarked(ctx, revokedKey(g.RequestID))
	if err != nil {
		return nil, err
	}
	if revoked {
		return nil, fosite.ErrNotFound
	}
	client, err := s.findClient(ctx, g.ClientID)
	if err != nil {
		return nil, err
	}
	g.Scopes = strings.Join(dropRetiredScopes(client, strings.Fields(g.Scopes)), " ")
	r := g.request(client, s.mcpResource)
	r.GetSession().SetExpiresAt(fosite.RefreshToken, g.ExpiresAt)
	return r, nil
}

// usedRefreshToken answers GetRefreshTokenSession for a token without a record.
func (s *store) usedRefreshToken(ctx context.Context, signature string) (fosite.Requester, error) {
	var used usedGrant
	if err := s.kv.Get(ctx, usedRefreshKey(signature), &used); err != nil {
		return nil, orNotFound(err)
	}
	if s.now().Sub(used.At) <= reuseGrace {
		return nil, fosite.ErrNotFound
	}
	slog.WarnContext(ctx, "refresh token used again, revoking its session",
		"client_id", used.ClientID)
	return reusedRequest(used.RequestID, used.ClientID), fosite.ErrInactiveToken
}

// RotateRefreshToken implements oauth2.CoreStorage. Of two uses at once, the
// one that loses gets fosite.ErrNotFound.
func (s *store) RotateRefreshToken(
	ctx context.Context,
	_ string,
	refreshTokenSignature string,
) (err error) {
	ctx, span := tracer.Start(ctx, "RotateRefreshToken")
	defer span.End()
	g, err := s.readGrant(ctx, refreshKey, refreshTokenSignature)
	if err != nil {
		return err
	}
	// The marker comes first: if this stops in between, the token still works,
	// since its record counts for more. The other way round it would be used
	// without a trace.
	if err := s.kv.Put(ctx, usedRefreshKey(refreshTokenSignature),
		usedGrant{RequestID: g.RequestID, ClientID: g.ClientID, At: s.now()},
		s.refreshMarkerTTL(ctx),
	); err != nil {
		return err
	}
	return orNotFound(s.kv.Consume(ctx, refreshKey(refreshTokenSignature), &g))
}

// refreshMarkerTTL is how long the markers of used refresh tokens and revoked
// sessions last: longer than any refresh token there is by now.
func (s *store) refreshMarkerTTL(ctx context.Context) time.Duration {
	return s.lifespans.GetRefreshTokenLifespan(ctx) + markerSlack
}

// errNotRevoked means that a session goes on, although its code or refresh token
// was used twice.
var errNotRevoked = errors.New("session not revoked")

// revokeTimeout bounds how long a revocation goes on after its client is gone.
const revokeTimeout = 10 * time.Second

// detached is ctx for what must happen once a code or refresh token was seen to
// be used again. Whoever sent it can't stop that by hanging up.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
}

// RevokeRefreshToken implements oauth2.TokenRevocationStorage. It revokes every
// refresh token with requestID, also one that is being issued.
func (s *store) RevokeRefreshToken(ctx context.Context, requestID string) error {
	ctx, cancel := detached(ctx)
	defer cancel()
	if err := s.kv.Put(
		ctx, revokedKey(requestID), s.now(), s.refreshMarkerTTL(ctx),
	); err != nil {
		return fmt.Errorf("%w: %w", errNotRevoked, err)
	}
	return nil
}

// Models returns the GORM models this package persists. Their tables are
// created by db.Migrate.
func Models() []any {
	return []any{&RegisteredClient{}}
}

// retiredScopes are scopes clients used to request and have since stopped
// registering. Sessions granted before that still carry them, and fosite
// refuses a refresh whose scopes the client's current metadata no longer
// allows (invalid_scope), which would strand every such session.
var retiredScopes = []string{"transition:generic"}

// dropRetiredScopes removes retired scopes from a stored session's scopes when
// the client no longer registers them, so the refresh proceeds with the
// narrower grant. It only ever narrows: a client that still registers a scope
// keeps it, and new grants are checked by the scope strategy as before.
func dropRetiredScopes(client fosite.Client, scopes []string) []string {
	registered := client.GetScopes()
	kept := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		if slices.Contains(retiredScopes, scope) && !registered.Has(scope) {
			continue
		}
		kept = append(kept, scope)
	}
	return kept
}
