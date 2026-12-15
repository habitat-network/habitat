package utils

import (
	"time"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	// Registers the ES256K and ES256 signing methods for atcrypto keys.
	_ "github.com/bluesky-social/indigo/atproto/auth"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
)

// signingMethod is the JWT algorithm for key: ES256 for a P-256 key, ES256K
// for a K-256 one. (indigo's signing methods sign with whatever key they are
// given, so the header is all that differs, but verifiers such as the atproto
// PDS check it against the issuer's published key.)
func signingMethod(key atcrypto.PrivateKey) jwt.SigningMethod {
	if _, ok := key.(*atcrypto.PrivateKeyP256); ok {
		return jwt.GetSigningMethod("ES256")
	}
	return jwt.GetSigningMethod("ES256K")
}

func ServiceAuthToken(
	privateKey atcrypto.PrivateKey,
	iss syntax.DID,
	aud string,
	lxm *syntax.NSID,
	ttl *time.Duration,
) (string, error) {
	if ttl != nil {
		const maxTTL = 30 * time.Minute
		if *ttl > maxTTL {
			ttl = new(maxTTL)
		}
	} else {
		ttl = new(60 * time.Second)
	}
	return jwt.NewWithClaims(signingMethod(privateKey), jwt.MapClaims{
		"exp": jwt.NewNumericDate(time.Now().Add(*ttl)),
		"iat": jwt.NewNumericDate(time.Now()),
		"iss": iss.String(),
		"aud": aud,
		"jti": RandomNonce(16),
		"lxm": lxm,
	}).SignedString(privateKey)
}

// SpaceCredentialOpt customizes a space credential.
type SpaceCredentialOpt func(claims jwt.MapClaims)

// WithConfirmationKey binds the credential to a P-256 did:key via cnf.kid
// (RFC 7800): it is only usable with a request signature by that key.
func WithConfirmationKey(didKey string) SpaceCredentialOpt {
	return func(claims jwt.MapClaims) {
		claims["cnf"] = map[string]any{"kid": didKey}
	}
}

// ttlClaim carries the lifetime WithTTL asked for from the options to
// SpaceCredential, which removes it before signing.
const ttlClaim = "habitat:ttl"

// WithTTL asks for a credential that lives d. SpaceCredential clamps it with
// SpaceCredentialTTL for the space's type, so no caller gets a credential
// that outlives the rule for its space.
func WithTTL(d time.Duration) SpaceCredentialOpt {
	return func(claims jwt.MapClaims) {
		claims[ttlClaim] = d
	}
}

const (
	// DefaultSpaceCredentialTTL is the lifetime of a minted space credential.
	// Short expiry is the primary revocation mechanism for space credentials.
	DefaultSpaceCredentialTTL = 10 * time.Minute
	// MaxSpaceCredentialTTL is the longest a space credential may live.
	MaxSpaceCredentialTTL = 60 * time.Minute
	// BridgeSpaceCredentialTTL is the longest a credential for a bridge space
	// type may live: a reader the source revoked must lose access soon after
	// the next access sync, not when a long credential runs out.
	BridgeSpaceCredentialTTL = DefaultSpaceCredentialTTL
)

// SpaceCredentialTTL is the lifetime of a credential for a space of
// spaceType when requested was asked for: the default for requested <= 0,
// otherwise requested capped at BridgeSpaceCredentialTTL for a bridge space
// type and at MaxSpaceCredentialTTL for any other.
func SpaceCredentialTTL(spaceType syntax.NSID, requested time.Duration) time.Duration {
	if requested <= 0 {
		return DefaultSpaceCredentialTTL
	}
	if habitat_syntax.IsBridgeSpaceType(spaceType) {
		return min(requested, BridgeSpaceCredentialTTL)
	}
	return min(requested, MaxSpaceCredentialTTL)
}

// SpaceCredential mints a space credential issued by the space owner. Per the
// spaces alpha, a space authority resolves like any other account, so the
// credential is always signed with the owner's #atproto key.
func SpaceCredential(
	privateKey atcrypto.PrivateKey,
	space habitat_syntax.SpaceURI,
	opts ...SpaceCredentialOpt,
) (string, error) {
	now := time.Now()
	claims := jwt.MapClaims{
		"iss": space.SpaceAuthority(),
		"sub": space.AtSpace(),
		// Random unique identifier, used for revocation.
		"jti": RandomNonce(16),
	}
	for _, opt := range opts {
		opt(claims)
	}
	// iat and exp are set after the options run, so none can widen the
	// lifetime past the rule for the space's type.
	requested, _ := claims[ttlClaim].(time.Duration)
	delete(claims, ttlClaim)
	claims["iat"] = jwt.NewNumericDate(now)
	claims["exp"] = jwt.NewNumericDate(
		now.Add(SpaceCredentialTTL(space.SpaceType(), requested)),
	)
	return new(jwt.Token{
		Method: signingMethod(privateKey),
		Claims: claims,
		Header: map[string]any{
			"typ": "atproto-space-credential+jwt",
			"kid": "#atproto",
			"alg": signingMethod(privateKey).Alg(),
		},
	}).SignedString(privateKey)
}

func DelegationToken(
	privateKey atcrypto.PrivateKey,
	iss syntax.DID,
	kid string,
	space habitat_syntax.SpaceURI,
) (string, error) {
	return new(jwt.Token{
		Method: signingMethod(privateKey),
		Claims: jwt.MapClaims{
			"iss": iss,
			"sub": space.AtSpace().String(),
			"aud": space.SpaceAuthority().String() + "#atproto_pds",
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Minute).Unix(),
			"jti": RandomNonce(16),
		},
		Header: map[string]any{
			"typ": "atproto-space-delegation+jwt",
			"kid": kid,
			"alg": signingMethod(privateKey).Alg(),
		},
	}).SignedString(privateKey)
}
