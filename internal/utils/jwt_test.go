package utils_test

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/auth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/habitat-network/habitat/internal/did"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/stretchr/testify/require"
)

func TestServiceAuthToken(t *testing.T) {
	privKey, _ := atcrypto.GeneratePrivateKeyK256()
	aud := "audience"
	lxm := new(syntax.NSID("test.xrpc.endpoint"))
	token, err := utils.ServiceAuthToken(
		privKey,
		"did:web:example.com",
		aud,
		lxm,
		new(time.Hour),
	)
	require.NoError(t, err)

	pubKey, _ := privKey.PublicKey()
	dir := identity.NewMockDirectory()
	dir.Insert(*did.Web("example.com").AtprotoKey(pubKey.Multibase()).Build())
	validator := auth.ServiceAuthValidator{
		Audience: aud,
		Dir:      dir,
	}
	did, err := validator.Validate(t.Context(), token, lxm)
	require.NoError(t, err)
	require.Equal(t, "did:web:example.com", did.String())
}

// TestJWTAlgMatchesKey checks every token pear signs names the algorithm of
// the key it was signed with: a verifier such as the atproto PDS checks the
// header's alg against the issuer's published key and refuses a mismatch.
func TestJWTAlgMatchesKey(t *testing.T) {
	space := habitat_syntax.ConstructSpaceURI("did:web:example.com", "com.example.space", "self")
	k256, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	p256, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	for _, tt := range []struct {
		name string
		key  atcrypto.PrivateKey
		alg  string
	}{
		{"K-256", k256, "ES256K"},
		{"P-256", p256, "ES256"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tokens := map[string]func() (string, error){
				"service auth": func() (string, error) {
					return utils.ServiceAuthToken(tt.key, "did:web:example.com", "aud", nil, nil)
				},
				"space credential": func() (string, error) {
					return utils.SpaceCredential(tt.key, space)
				},
				"delegation token": func() (string, error) {
					return utils.DelegationToken(tt.key, "did:web:example.com", "#atproto", space)
				},
			}
			for kind, mint := range tokens {
				token, err := mint()
				require.NoError(t, err, kind)
				parsed, _, err := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{})
				require.NoError(t, err, kind)
				require.Equal(t, tt.alg, parsed.Header["alg"], kind)
			}
		})
	}
}

// credentialLifetime returns exp - iat of a minted space credential.
func credentialLifetime(t *testing.T, token string) time.Duration {
	t.Helper()
	claims := jwt.MapClaims{}
	_, _, err := jwt.NewParser().ParseUnverified(token, claims)
	require.NoError(t, err)
	// The asked lifetime is not signed into the credential.
	for name := range claims {
		require.Contains(t, []string{"iss", "sub", "iat", "exp", "jti", "cnf"}, name)
	}
	iat, err := claims.GetIssuedAt()
	require.NoError(t, err)
	exp, err := claims.GetExpirationTime()
	require.NoError(t, err)
	return exp.Sub(iat.Time)
}

const (
	bridgeSpace = habitat_syntax.SpaceURI(
		"at:space/did:web:example.com/network.habitat.bridge.fake.room/r",
	)
	docsSpace = habitat_syntax.SpaceURI("at:space/did:web:example.com/network.habitat.docs/d")
)

func TestSpaceCredentialTTLClampsBridge(t *testing.T) {
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	token, err := utils.SpaceCredential(key, bridgeSpace, utils.WithTTL(60*time.Minute))
	require.NoError(t, err)
	require.Equal(t, 600*time.Second, credentialLifetime(t, token))
}

func TestSpaceCredentialTTLAllowsLongerElsewhere(t *testing.T) {
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	token, err := utils.SpaceCredential(key, docsSpace, utils.WithTTL(60*time.Minute))
	require.NoError(t, err)
	require.Equal(t, 60*time.Minute, credentialLifetime(t, token))

	// Without WithTTL a credential keeps the default lifetime.
	token, err = utils.SpaceCredential(key, docsSpace)
	require.NoError(t, err)
	require.Equal(t, utils.DefaultSpaceCredentialTTL, credentialLifetime(t, token))
}

// No option can widen a credential's lifetime past the rule for its space
// type, even one that writes exp itself.
func TestSpaceCredentialOptsCannotWidenLifetime(t *testing.T) {
	key, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	widen := func(claims jwt.MapClaims) {
		claims["exp"] = jwt.NewNumericDate(time.Now().Add(24 * time.Hour))
	}
	for _, tt := range []struct {
		space            habitat_syntax.SpaceURI
		plain, askedHour time.Duration
	}{
		{bridgeSpace, utils.BridgeSpaceCredentialTTL, utils.BridgeSpaceCredentialTTL},
		{docsSpace, utils.DefaultSpaceCredentialTTL, utils.MaxSpaceCredentialTTL},
	} {
		token, err := utils.SpaceCredential(key, tt.space, widen)
		require.NoError(t, err)
		require.Equal(t, tt.plain, credentialLifetime(t, token), tt.space)
		// An exp written after WithTTL does not win either.
		token, err = utils.SpaceCredential(key, tt.space, utils.WithTTL(time.Hour), widen)
		require.NoError(t, err)
		require.Equal(t, tt.askedHour, credentialLifetime(t, token), tt.space)
	}
}

func TestSpaceCredentialTTL(t *testing.T) {
	bridge := syntax.NSID("network.habitat.bridge.fake.room")
	docs := syntax.NSID("network.habitat.docs")
	for _, tt := range []struct {
		name      string
		spaceType syntax.NSID
		requested time.Duration
		want      time.Duration
	}{
		{"bridge default", bridge, 0, utils.DefaultSpaceCredentialTTL},
		{"bridge negative", bridge, -time.Minute, utils.DefaultSpaceCredentialTTL},
		{"bridge shorter", bridge, 5 * time.Minute, 5 * time.Minute},
		{"bridge longer", bridge, time.Hour, utils.BridgeSpaceCredentialTTL},
		{"docs default", docs, 0, utils.DefaultSpaceCredentialTTL},
		{"docs longer", docs, 30 * time.Minute, 30 * time.Minute},
		{"docs past max", docs, 2 * time.Hour, utils.MaxSpaceCredentialTTL},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, utils.SpaceCredentialTTL(tt.spaceType, tt.requested))
		})
	}
	require.Equal(t, 10*time.Minute, utils.BridgeSpaceCredentialTTL)
}
