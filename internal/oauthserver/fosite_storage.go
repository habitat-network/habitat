package oauthserver

import (
	"context"
	"errors"
	"fmt"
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

var tracer = otel.Tracer("github.com/habitat-network/habitat/internal/oauthserver")

type store struct {
	db                       *gorm.DB
	approvedJwtBearerClients ApprovedClientStore
	clientMeta               *clientmetadata.Resolver
	// kv holds pushed authorization requests, authorization codes and refresh
	// tokens. It must already be namespaced.
	kv keyval.Store
	// mcpResource is the MCP server's base URL, the audience a refresh token
	// issued before audiences were stored may gain.
	mcpResource string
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
) (*store, error) {
	return &store{
		db:                       db,
		approvedJwtBearerClients: approvedJwtBearerClients,
		clientMeta:               clientMeta,
		kv:                       kv,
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

// ClientAssertionJWTValid implements fosite.Storage. Client assertion JWTs are
// never checked (see SetClientAssertionJWT), so there is nothing to validate.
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

// IsJWTUsed implements rfc7523.RFC7523KeyStorage. Assertion JTIs are never
// tracked (see SetClientAssertionJWT), so none are ever considered used.
func (s *store) IsJWTUsed(ctx context.Context, jti string) (bool, error) {
	return false, nil
}

// MarkJWTUsedForTime implements rfc7523.RFC7523KeyStorage.
func (s *store) MarkJWTUsedForTime(ctx context.Context, jti string, exp time.Time) error {
	return nil
}

// SetClientAssertionJWT implements fosite.Storage. Client assertion JWTs are
// never checked by this server (see ClientAssertionJWTValid), so tracking
// them is unnecessary.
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
	span.SetAttributes(attribute.String("auth_signature", signature))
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
	span.SetAttributes(attribute.String("auth_signature", signature))

	g, client, err := s.getGrant(ctx, codeKey(signature))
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

// getGrant returns the grant stored at key, and its client. The error is
// fosite.ErrNotFound only if there is no grant. Any other means that it can't be
// read now, which must not look to the client like a bad code or token.
func (s *store) getGrant(ctx context.Context, key string) (grant, *client, error) {
	var g grant
	if err := s.kv.Get(ctx, key, &g); err != nil {
		if errors.Is(err, keyval.ErrNotFound) {
			err = errors.Join(fosite.ErrNotFound, err)
		}
		return grant{}, nil, err
	}
	client, err := s.findClient(ctx, g.ClientID)
	if err != nil {
		return grant{}, nil, err
	}
	return g, client, nil
}

// InvalidateAuthorizeCodeSession implements oauth2.CoreStorage.
func (s *store) InvalidateAuthorizeCodeSession(ctx context.Context, signature string) (err error) {
	return ignoreNotFound(s.kv.Delete(ctx, codeKey(signature)))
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
// goes with the code's grant, in InvalidateAuthorizeCodeSession.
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
	g, client, err := s.getGrant(ctx, codeKey(signature))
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

// RevokeAccessToken implements oauth2.TokenRevocationStorage.
func (s *store) RevokeAccessToken(ctx context.Context, requestID string) error {
	return fmt.Errorf("access token revocation not supported")
}

// CreateRefreshTokenSession implements oauth2.CoreStorage.
func (s *store) CreateRefreshTokenSession(
	ctx context.Context,
	signature string,
	accessSignature string,
	request fosite.Requester,
) error {
	ctx, span := tracer.Start(ctx, "CreateRefreshTokenSession")
	defer span.End()
	span.SetAttributes(
		attribute.String("refresh_signature", signature),
		attribute.String("access_signature", accessSignature),
		attribute.String("client_id", request.GetClient().GetID()),
	)

	return s.putGrant(ctx, refreshKey(signature), grantFrom(request, fosite.RefreshToken))
}

// DeleteRefreshTokenSession implements oauth2.CoreStorage.
func (s *store) DeleteRefreshTokenSession(ctx context.Context, signature string) error {
	ctx, span := tracer.Start(ctx, "DeleteRefreshTokenSession")
	defer span.End()
	span.SetAttributes(attribute.String("refresh_signature", signature))
	return ignoreNotFound(s.kv.Delete(ctx, refreshKey(signature)))
}

// GetRefreshTokenSession implements oauth2.CoreStorage.
func (s *store) GetRefreshTokenSession(
	ctx context.Context,
	signature string,
	_ fosite.Session,
) (fosite.Requester, error) {
	ctx, span := tracer.Start(ctx, "GetRefreshTokenSession")
	defer span.End()
	span.SetAttributes(attribute.String("refresh_signature", signature))

	g, client, err := s.getGrant(ctx, refreshKey(signature))
	if err != nil {
		return nil, err
	}
	g.Scopes = strings.Join(dropRetiredScopes(client, strings.Fields(g.Scopes)), " ")
	r := g.request(client, s.mcpResource)
	r.GetSession().SetExpiresAt(fosite.RefreshToken, g.ExpiresAt)
	return r, nil
}

// RotateRefreshToken implements oauth2.CoreStorage.
func (s *store) RotateRefreshToken(
	ctx context.Context,
	requestID string,
	refreshTokenSignature string,
) (err error) {
	ctx, span := tracer.Start(ctx, "RotateRefreshToken")
	defer span.End()
	span.SetAttributes(
		attribute.String("request_id", requestID),
		attribute.String("refresh_signature", refreshTokenSignature),
	)
	return s.DeleteRefreshTokenSession(ctx, refreshTokenSignature)
}

// RevokeRefreshToken implements oauth2.TokenRevocationStorage.
func (s *store) RevokeRefreshToken(_ context.Context, _ string) error {
	return fmt.Errorf("refresh token revocation not supported")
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
