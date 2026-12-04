package authn

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/habitat-network/habitat/internal/did"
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

// refusal validates token and returns the response's status, XRPC error
// name and WWW-Authenticate header.
func (f serviceAuthFixture) refusal(t *testing.T, token string) (int, string, string) {
	t.Helper()
	w := httptest.NewRecorder()
	credInfo, ok := f.method.Validate(w, newTestRequest(t, token))
	require.False(t, ok)
	require.Nil(t, credInfo)
	var body struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return w.Code, body.Error, w.Header().Get("WWW-Authenticate")
}

func TestServiceAuth_AcceptsInstanceDID(t *testing.T) {
	f := newServiceAuthFixture(t)
	for _, aud := range []string{
		testInstanceDID.String(),
		testInstanceDID.String() + "#atgrp",
	} {
		t.Run(aud, func(t *testing.T) {
			w := httptest.NewRecorder()
			credInfo, ok := f.method.Validate(w, newTestRequest(t, f.token(t, aud, testLxm)))
			require.True(t, ok, w.Body.String())
			require.Equal(t, testUserDID, credInfo.Subject)
			require.Equal(t, ValidatorMethodServiceAuth, credInfo.Method)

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
	w := httptest.NewRecorder()
	credInfo, ok := f.method.Validate(w, newTestRequest(t, f.token(t, aud, testLxm)))
	require.True(t, ok, w.Body.String())
	require.Equal(t, testUserDID, credInfo.Subject)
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
			code, name, _ := f.refusal(t, f.token(t, aud, testLxm))
			require.Equal(t, http.StatusUnauthorized, code)
			require.Equal(t, "BadJwtAudience", name)

			_, err := f.method.Authenticate(newTestRequest(t, f.token(t, aud, testLxm)))
			require.ErrorIs(t, err, ErrInvalidCredential)
			require.Equal(t, "BadJwtAudience", ErrorName(err))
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
			code, name, _ := f.refusal(t, tt.token)
			require.Equal(t, http.StatusUnauthorized, code)
			require.Equal(t, tt.want, name)
		})
	}
}

func TestServiceAuth_RefusalHasNoWWWAuthenticate(t *testing.T) {
	f := newServiceAuthFixture(t)
	for _, token := range []string{
		"",
		"not-a-jwt",
		f.token(t, testGroupDID.String(), testLxm),
		f.token(t, testInstanceDID.String(), syntax.NSID("io.example.other")),
	} {
		_, _, header := f.refusal(t, token)
		require.Empty(t, header)
	}
}

func TestServiceAuth_CanHandle(t *testing.T) {
	f := newServiceAuthFixture(t)
	r := httptest.NewRequest("GET", "/", http.NoBody)
	r.Header.Set("Authorization", "Bearer "+f.token(t, testInstanceDID.String(), testLxm))
	require.True(t, f.method.CanHandle(r))
}
