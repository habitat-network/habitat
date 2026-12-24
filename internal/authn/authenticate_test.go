package authn_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/did"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/telemetry"
	"github.com/habitat-network/habitat/internal/utils"
)

// fakeOAuth is an OAuth [authn.Verifier] that recognizes one bearer token
// and returns the caller it stands for, as the OAuth server does: a struct
// literal with no access rules.
type fakeOAuth map[string]authn.Caller

func (f fakeOAuth) CanHandle(r *http.Request) bool {
	return r.Header.Get("Habitat-Auth-Method") == "oauth"
}

func (f fakeOAuth) Authenticate(r *http.Request) (authn.Caller, error) {
	caller, ok := f[r.Header.Get("Authorization")]
	if !ok {
		return nil, authn.ErrInvalidCredential
	}
	return caller, nil
}

func oauthRequest(token string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/xrpc/io.example.test", http.NoBody)
	r.Header.Set("Authorization", token)
	r.Header.Set("Habitat-Auth-Method", "oauth")
	return r
}

// failingKV is a [keyval.KV] whose reads fail, as a revocation store that is
// down does.
type failingKV struct{ keyval.KV }

var errStoreDown = errors.New("store is down")

func (failingKV) Get(context.Context, string, any) error { return errStoreDown }

// Authenticate takes no http.ResponseWriter, so it cannot answer a request:
// these tests check who it names and which error it returns.
func TestAuthenticatorNamesTheCaller(t *testing.T) {
	h := setupHost(t)
	ctx := t.Context()
	const lxm = syntax.NSID("io.example.test")

	// The directory knows alice, who signs service auth tokens and, as a
	// space authority, space credentials.
	dir := identity.NewMockDirectory()
	aliceKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	alicePub, err := aliceKey.PublicKey()
	require.NoError(t, err)
	dir.Insert(*did.New(alice).AtprotoKey(alicePub.Multibase()).Build())
	const hostDID = syntax.DID("did:plc:host")

	oauth := fakeOAuth{
		"personal": authn.Account{DID: alice, Scopes: fullScopes(alice)},
		"group": authn.GroupSession{
			Group: h.group, Authorizer: admin, Scopes: fullScopes(h.group),
		},
	}
	authenticator := authn.NewAuthenticator(
		h.access,
		oauth,
		authn.NewServiceAuthMethod(dir, hostDID, "https://host.test"),
		authn.NewSpaceCredentialAuthMethod(dir, newRevocations(t)),
	)
	all := []authn.ValidatorMethod{
		authn.ValidatorMethodOAuth,
		authn.ValidatorMethodServiceAuth,
		authn.ValidatorMethodSpaceCredential,
	}

	serviceRequest := func(t *testing.T, aud string) *http.Request {
		t.Helper()
		token, err := utils.ServiceAuthToken(aliceKey, alice, aud, new(lxm), nil)
		require.NoError(t, err)
		r := httptest.NewRequest(http.MethodGet, "/xrpc/"+lxm.String(), http.NoBody)
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	credentialRequest := func(t *testing.T, audience string) *http.Request {
		t.Helper()
		key, kid := newBindingKey(t)
		token, err := utils.SpaceCredential(aliceKey, h.personal, utils.WithConfirmationKey(kid))
		require.NoError(t, err)
		return presentCredential(t, "/", token, key, audience)
	}

	t.Run("a personal OAuth token is an account", func(t *testing.T) {
		caller, err := authenticator.Authenticate(oauthRequest("personal"), all...)
		require.NoError(t, err)
		subject, ok := caller.Subject()
		require.True(t, ok)
		require.Equal(t, alice, subject)
		_, ok = caller.AsGroupSession()
		require.False(t, ok)
		// The verifier's literal denied everything; the authenticator gave
		// it the host's rules.
		require.ErrorIs(t, oauth["personal"].ReadSpace(ctx, h.personal), authn.ErrDenied)
		require.NoError(t, caller.ReadSpace(ctx, h.personal))
		require.ErrorIs(t, caller.ReadSpace(ctx, h.docs), authn.ErrDenied)
	})

	t.Run("a group OAuth token is a group session with its authorizer", func(t *testing.T) {
		caller, err := authenticator.Authenticate(oauthRequest("group"), all...)
		require.NoError(t, err)
		subject, ok := caller.Subject()
		require.True(t, ok)
		require.Equal(t, h.group, subject)
		session, ok := caller.AsGroupSession()
		require.True(t, ok)
		require.Equal(t, h.group, session.Group)
		require.Equal(t, admin, session.Authorizer)
		require.True(t, session.Scopes.ReadAccess(h.docs) == scope.ReadAll)
		require.NoError(t, caller.ReadSpace(ctx, h.docs))
		require.NoError(t, session.WriteRepo(ctx, h.docs, h.group))
	})

	t.Run("service auth is a service", func(t *testing.T) {
		caller, err := authenticator.Authenticate(serviceRequest(t, hostDID.String()), all...)
		require.NoError(t, err)
		require.Equal(t, h.access.Service(alice), caller)
		require.NoError(t, caller.ReadSpace(ctx, h.personal))
		require.ErrorIs(
			t, caller.ManageSpace(ctx, h.personal, authn.ManageUpdate), authn.ErrDenied,
		)
	})

	t.Run("a space credential is a space credential", func(t *testing.T) {
		caller, err := authenticator.Authenticate(credentialRequest(t, alice.String()), all...)
		require.NoError(t, err)
		_, ok := caller.Subject()
		require.False(t, ok)
		require.NoError(t, caller.ReadSpace(ctx, h.personal))
		require.ErrorIs(t, caller.ReadSpace(ctx, h.lent), authn.ErrDenied)
		require.ErrorIs(t, caller.WriteRepo(ctx, h.personal, alice), authn.ErrDenied)
	})

	t.Run("a method that is not accepted is no credential", func(t *testing.T) {
		requests := map[authn.ValidatorMethod]*http.Request{
			authn.ValidatorMethodOAuth:           oauthRequest("personal"),
			authn.ValidatorMethodServiceAuth:     serviceRequest(t, hostDID.String()),
			authn.ValidatorMethodSpaceCredential: credentialRequest(t, alice.String()),
		}
		for method, r := range requests {
			var others []authn.ValidatorMethod
			for _, other := range all {
				if other != method {
					others = append(others, other)
				}
			}
			_, err := authenticator.Authenticate(r, others...)
			require.ErrorIs(t, err, authn.ErrNoCredential, method)
			_, err = authenticator.Authenticate(r)
			require.ErrorIs(t, err, authn.ErrNoCredential, method)
			_, err = authenticator.Authenticate(r, authn.ValidatorMethodNone)
			require.ErrorIs(t, err, authn.ErrNoCredential, method)
			_, err = authenticator.Authenticate(r, method)
			require.NoError(t, err, method)
		}
	})

	t.Run("no credential", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/xrpc/"+lxm.String(), http.NoBody)
		caller, err := authenticator.Authenticate(r, all...)
		require.ErrorIs(t, err, authn.ErrNoCredential)
		require.NotErrorIs(t, err, authn.ErrInvalidCredential)
		require.Nil(t, caller)
	})

	t.Run("a method that is not offered is no credential", func(t *testing.T) {
		oauthOnly := authn.NewAuthenticator(h.access, oauth, nil, nil)
		_, err := oauthOnly.Authenticate(serviceRequest(t, hostDID.String()), all...)
		require.ErrorIs(t, err, authn.ErrNoCredential)
	})

	t.Run("invalid credentials", func(t *testing.T) {
		tampered := credentialRequest(t, alice.String())
		tampered.Header.Set("Atproto-Space-Audience", "did:plc:elsewhere")
		elsewhere := credentialRequest(t, "did:plc:elsewhere")
		for name, r := range map[string]*http.Request{
			"unknown OAuth token":                        oauthRequest("forged"),
			"service token for another audience":         serviceRequest(t, "did:plc:elsewhere"),
			"credential with a tampered audience":        tampered,
			"credential presented for another audience":  elsewhere,
			"service token on a path that is not a call": pathRequest(serviceRequest(t, hostDID.String()), "/"),
		} {
			caller, err := authenticator.Authenticate(r, all...)
			require.ErrorIs(t, err, authn.ErrInvalidCredential, name)
			require.NotErrorIs(t, err, authn.ErrNoCredential, name)
			require.Nil(t, caller, name)
		}
	})

	t.Run("a rejected credential says how clients are told", func(t *testing.T) {
		strangerKey, err := atcrypto.GeneratePrivateKeyK256()
		require.NoError(t, err)
		key, kid := newBindingKey(t)
		forged, err := utils.SpaceCredential(
			strangerKey, h.personal, utils.WithConfirmationKey(kid),
		)
		require.NoError(t, err)
		_, err = authenticator.Authenticate(
			presentCredential(t, "/", forged, key, alice.String()), all...,
		)
		require.ErrorIs(t, err, authn.ErrMalformedCredential)
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
		require.Equal(t, "failed to parse token", authn.Reason(err))

		_, err = authenticator.Authenticate(credentialRequest(t, "did:plc:elsewhere"), all...)
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
		require.NotErrorIs(t, err, authn.ErrMalformedCredential)
		require.Equal(t, "credential signed for another audience", authn.Reason(err))

		_, err = authenticator.Authenticate(serviceRequest(t, "did:plc:elsewhere"), all...)
		require.NotErrorIs(t, err, authn.ErrMalformedCredential)
		require.Equal(t, "token is not addressed to this host", authn.Reason(err))
		require.Equal(t, "BadJwtAudience", authn.ErrorName(err))

		require.ErrorIs(t, authn.ErrInvalidToken, authn.ErrInvalidCredential)
		require.NotErrorIs(t, authn.ErrInvalidToken, authn.ErrMalformedCredential)
		require.Empty(t, authn.Reason(authn.ErrInvalidToken))
		require.Empty(t, authn.Reason(authn.ErrNoCredential))
	})

	t.Run("a revoked credential is invalid, by name", func(t *testing.T) {
		revocations := newRevocations(t)
		revoking := authn.NewAuthenticator(
			h.access, nil, nil, authn.NewSpaceCredentialAuthMethod(dir, revocations),
		)
		key, kid := newBindingKey(t)
		token, err := utils.SpaceCredential(
			aliceKey, h.personal, utils.WithConfirmationKey(kid),
			func(claims jwt.MapClaims) { claims["jti"] = "revoked-jti" },
		)
		require.NoError(t, err)
		present := func() *http.Request {
			return presentCredential(t, "/", token, key, alice.String())
		}
		_, err = revoking.Authenticate(present(), authn.ValidatorMethodSpaceCredential)
		require.NoError(t, err)
		require.NoError(t, revocations.Revoke(ctx, h.personal, []string{"revoked-jti"}))
		_, err = revoking.Authenticate(present(), authn.ValidatorMethodSpaceCredential)
		require.ErrorIs(t, err, authn.ErrCredentialRevoked)
		require.ErrorIs(t, err, authn.ErrInvalidCredential)
	})

	t.Run("a failure to check is not an invalid credential", func(t *testing.T) {
		down := authn.NewCredentialRevocations(failingKV{keyval_testutil.New(t)})
		failing := authn.NewAuthenticator(
			h.access, nil, nil, authn.NewSpaceCredentialAuthMethod(dir, down),
		)
		_, err := failing.Authenticate(
			credentialRequest(t, alice.String()), authn.ValidatorMethodSpaceCredential,
		)
		require.ErrorIs(t, err, errStoreDown)
		require.NotErrorIs(t, err, authn.ErrInvalidCredential)
		require.NotErrorIs(t, err, authn.ErrNoCredential)
	})
}

// pathRequest returns r addressed to path.
func pathRequest(r *http.Request, path string) *http.Request {
	r.URL.Path = path
	return r
}

func TestAuthenticatorNamesAnInstallationOnTheSpan(t *testing.T) {
	h := setupHost(t)
	app := h.install(t, fullScopes(h.group), docsSlice...)
	authenticator := authn.NewAuthenticator(h.access, fakeOAuth{"app": app}, nil, nil)
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
	ctx, span := tracer.Start(t.Context(), "request")
	_, err := authenticator.Authenticate(
		oauthRequest("app").WithContext(ctx), authn.ValidatorMethodOAuth)
	require.NoError(t, err)
	span.End()

	require.Len(t, recorder.Ended(), 1)
	require.Subset(t, recorder.Ended()[0].Attributes(), []attribute.KeyValue{
		telemetry.Org(h.group),
		attribute.String("habitat.app.client_id", string(testApp)),
		attribute.String("habitat.app.installation_id", string(app.ID)),
	})
}
