package authn

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/habitat-network/habitat/internal/did"
	"github.com/habitat-network/habitat/internal/signedtoken"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/stretchr/testify/require"
)

var testLxm = syntax.NSID("io.example.test")

const (
	testElsewhereHost   = "elsewhere.example"
	testInstanceHost    = "pear.test"
	testHabitatEndpoint = "https://pear.test"
)

var (
	testInstanceDID = syntax.DID("did:web:" + testInstanceHost)
	// testGroupDID is a group this instance hosts: its #atgrp service is
	// this instance, but it is not the host.
	testGroupDID = syntax.DID("did:web:org." + testInstanceHost)
	testUserDID  = syntax.DID("did:plc:test")
)

func newTestRequest(t *testing.T, token string) *http.Request {
	t.Helper()
	r := httptest.NewRequest("GET", "/xrpc/io.example.test", http.NoBody)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

// serviceAuthFixture is a directory holding a user with a signing key (the
// token's issuer), this instance, and a group it hosts, and the method
// configured as that instance.
type serviceAuthFixture struct {
	dir     *identity.MockDirectory
	userKey atcrypto.PrivateKey
	method  *AtprotoServiceAuthMethod
}

func newServiceAuthFixture(t *testing.T) serviceAuthFixture {
	t.Helper()
	dir := identity.NewMockDirectory()
	userKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	userPub, err := userKey.PublicKey()
	require.NoError(t, err)
	dir.Insert(*did.New(testUserDID).AtprotoKey(userPub.Multibase()).Build())
	dir.Insert(*did.Web(testInstanceHost).Atgrp(testHabitatEndpoint).Build())
	dir.Insert(*did.Web("org." + testInstanceHost).
		Atgrp(testHabitatEndpoint).
		ATProtoPDS(testHabitatEndpoint).
		Build())
	dir.Insert(*did.Web(testElsewhereHost).ATProtoPDS("https://" + testElsewhereHost).Build())
	return serviceAuthFixture{
		dir:     dir,
		userKey: userKey,
		method:  NewServiceAuthMethod(dir, testInstanceDID, testHabitatEndpoint),
	}
}

func (f serviceAuthFixture) token(t *testing.T, aud string, lxm syntax.NSID) string {
	t.Helper()
	token, err := utils.ServiceAuthToken(f.userKey, testUserDID, aud, &lxm, nil)
	require.NoError(t, err)
	return token
}

// refusal authenticates token, which must be refused, and returns the XRPC
// error name it is refused with. authnhttp answers a named refusal 401 with
// no WWW-Authenticate.
func (f serviceAuthFixture) refusal(t *testing.T, token string) string {
	t.Helper()
	caller, err := f.method.Authenticate(newTestRequest(t, token))
	require.ErrorIs(t, err, ErrInvalidCredential)
	require.Nil(t, caller)
	return ErrorName(err)
}

func TestServiceAuth_AcceptsInstanceDID(t *testing.T) {
	f := newServiceAuthFixture(t)
	for _, aud := range []string{
		testInstanceDID.String(),
		testInstanceDID.String() + "#atgrp",
	} {
		t.Run(aud, func(t *testing.T) {
			caller, err := f.method.Authenticate(newTestRequest(t, f.token(t, aud, testLxm)))
			require.NoError(t, err)
			require.Equal(t, Service{DID: testUserDID}, caller)
		})
	}
}

// TestServiceAuth_AcceptsHostedRepoAsPDS: a PDS notifying a space's
// authority of a write (com.atproto.space.notifyRepoUpdate) addresses it as
// <authority>#atproto_pds. For a group this instance hosts, that's this
// instance acting as the group's PDS, not as its group host.
func TestServiceAuth_AcceptsHostedRepoAsPDS(t *testing.T) {
	f := newServiceAuthFixture(t)
	aud := testGroupDID.String() + "#atproto_pds"
	caller, err := f.method.Authenticate(newTestRequest(t, f.token(t, aud, testLxm)))
	require.NoError(t, err)
	require.Equal(t, Service{DID: testUserDID}, caller)
}

func TestServiceAuth_RefusesGroupAudience(t *testing.T) {
	f := newServiceAuthFixture(t)
	for _, aud := range []string{
		testGroupDID.String(),
		testGroupDID.String() + "#atgrp",
		"did:web:" + testElsewhereHost,
		"did:web:" + testElsewhereHost + "#atproto_pds",
	} {
		t.Run(aud, func(t *testing.T) {
			require.Equal(t, "BadJwtAudience", f.refusal(t, f.token(t, aud, testLxm)))
		})
	}
}

func TestServiceAuth_RefusalNames(t *testing.T) {
	f := newServiceAuthFixture(t)
	aud := testInstanceDID.String()

	unknownKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	unknownIss, err := utils.ServiceAuthToken(
		unknownKey, syntax.DID("did:plc:nobody"), aud, &testLxm, nil,
	)
	require.NoError(t, err)

	otherKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	badSignature, err := utils.ServiceAuthToken(otherKey, testUserDID, aud, &testLxm, nil)
	require.NoError(t, err)

	// A JWS with no aud claim at all.
	noAud, err := jwt.NewWithClaims(jwt.GetSigningMethod("ES256K"), jwt.MapClaims{
		"iss": testUserDID.String(),
		"iat": jwt.NewNumericDate(time.Now()),
		"exp": jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}).SignedString(f.userKey)
	require.NoError(t, err)

	tests := []struct {
		name  string
		token string
		want  string
	}{
		{"missing", "", "AuthMissing"},
		{"garbage", "not-a-jwt", "BadJwt"},
		{"bad signature", badSignature, "BadJwt"},
		{"no audience", noAud, "BadJwtAudience"},
		{"wrong lxm", f.token(t, aud, syntax.NSID("io.example.other")), "BadJwtLexiconMethod"},
		{"unknown iss", unknownIss, "BadJwtIss"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, f.refusal(t, tt.token))
		})
	}
}

func TestServiceAuth_CanHandle(t *testing.T) {
	f := newServiceAuthFixture(t)
	r := httptest.NewRequest("GET", "/", http.NoBody)
	r.Header.Set("Authorization", "Bearer "+f.token(t, testInstanceDID.String(), testLxm))
	require.True(t, f.method.CanHandle(r))
}

// Anyone can send an Authorization header, and go-jose decodes a key in a
// token's header while it parses the token.
func TestServiceAuth_ChecksTheTokenFirst(t *testing.T) {
	f := newServiceAuthFixture(t)
	claims := func(more map[string]any) map[string]any {
		all := map[string]any{
			"iss": testUserDID, "aud": testInstanceDID, "lxm": testLxm, "jti": "once",
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(),
		}
		for name, value := range more {
			all[name] = value
		}
		return all
	}
	// sign signs right, so that nothing else is wrong with the token.
	sign := func(header, claims map[string]any) string {
		var parts []string
		for _, part := range []map[string]any{header, claims} {
			raw, err := json.Marshal(part)
			require.NoError(t, err)
			parts = append(parts, base64.RawURLEncoding.EncodeToString(raw))
		}
		signature, err := f.userKey.HashAndSign([]byte(strings.Join(parts, ".")))
		require.NoError(t, err)
		return strings.Join(append(parts, base64.RawURLEncoding.EncodeToString(signature)), ".")
	}
	header := map[string]any{"alg": "ES256K", "typ": "JWT"}

	for _, fine := range []string{
		sign(header, claims(nil)),
		"  " + sign(header, claims(nil)), // RFC 7235 allows more than one space
		sign(header, claims(map[string]any{"padding": strings.Repeat("x", 30_000)})),
	} {
		require.True(t, f.method.CanHandle(newTestRequest(t, fine)))
		caller, err := f.method.Authenticate(newTestRequest(t, fine))
		require.NoError(t, err)
		require.Equal(t, Service{DID: testUserDID}, caller)
	}

	hostKey, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	hostPub, err := hostKey.PublicKey()
	require.NoError(t, err)
	jwk, err := hostPub.JWK()
	require.NoError(t, err)
	for name, token := range map[string]string{
		"a key in the header": sign(
			map[string]any{"alg": "ES256K", "typ": "JWT", "jwk": jwk}, claims(nil),
		),
		"too long": sign(header, claims(map[string]any{
			"padding": strings.Repeat("x", signedtoken.MaxLength),
		})),
	} {
		t.Run(name, func(t *testing.T) {
			require.False(t, f.method.CanHandle(newTestRequest(t, token)))
			require.Equal(t, "BadJwt", f.refusal(t, token))
		})
	}
}
