package authn

import (
	"context"
	"net/http"
	"strings"

	"github.com/bluesky-social/indigo/atproto/auth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/go-jose/go-jose/v3/jwt"
)

// NewServiceAuthMethod accepts service auth addressed to this instance,
// instanceDID, alone: as the reference group host does, a token's aud must
// be instanceDID or instanceDID#<service>, never a group the instance hosts.
// The caller is the token's issuer, resolved through directory; the group a
// call is about is named in the request.
func NewServiceAuthMethod(
	directory identity.Directory,
	instanceDID syntax.DID,
) *AtprotoServiceAuthMethod {
	return &AtprotoServiceAuthMethod{dir: directory, instanceDID: instanceDID}
}

type AtprotoServiceAuthMethod struct {
	dir         identity.Directory
	instanceDID syntax.DID
}

var (
	_ Validator = (*AtprotoServiceAuthMethod)(nil)
	_ Verifier  = (*AtprotoServiceAuthMethod)(nil)
)

// CanHandle implements [Validator].
func (p *AtprotoServiceAuthMethod) CanHandle(r *http.Request) bool {
	tokenStr, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found {
		return false
	}
	token, err := jwt.ParseSigned(tokenStr)
	if err != nil {
		return false
	}
	return token.Headers[0].ExtraHeaders["typ"] == "JWT"
}

// Validate implements [Validator].
func (p *AtprotoServiceAuthMethod) Validate(
	w http.ResponseWriter,
	r *http.Request,
	scopes ...string,
) (*CredentialInfo, bool) {
	did, err := p.verify(r)
	if err != nil {
		writeVerifyError(r.Context(), w, err)
		return nil, false
	}
	return &CredentialInfo{
		Subject: did,
		Method:  ValidatorMethodServiceAuth,
	}, true
}

// Authenticate implements [Verifier].
func (p *AtprotoServiceAuthMethod) Authenticate(r *http.Request) (Caller, error) {
	did, err := p.verify(r)
	if err != nil {
		return nil, err
	}
	return Service{DID: did}, nil
}

// The names a refused service auth token is answered with (401, no
// WWW-Authenticate), as the reference group host names them.
const (
	errAuthMissing         = "AuthMissing"
	errBadJwt              = "BadJwt"
	errBadJwtAudience      = "BadJwtAudience"
	errBadJwtIss           = "BadJwtIss"
	errBadJwtLexiconMethod = "BadJwtLexiconMethod"
)

// serviceAuthClaims are the claims verify reads before checking the
// signature.
type serviceAuthClaims struct {
	jwt.Claims
	Lxm string `json:"lxm"`
}

// verify checks r's service auth token: that it is addressed to this
// instance, for the method r calls, and signed by its issuer, whose DID it
// returns. A token that fails is a rejection named for why.
func (p *AtprotoServiceAuthMethod) verify(r *http.Request) (syntax.DID, error) {
	ctx := r.Context()
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found || token == "" {
		return "", rejectNamed(errAuthMissing, "no service auth token", nil)
	}
	_, nsidStr, _ := strings.Cut(r.URL.Path, "/xrpc/")
	nsid, err := syntax.ParseNSID(nsidStr)
	if err != nil {
		return "", rejectNamed(errBadJwtLexiconMethod, "failed to parse nsid", err)
	}
	jwtToken, err := jwt.ParseSigned(token)
	if err != nil {
		return "", rejectNamed(errBadJwt, "failed to parse token", err)
	}
	claims := serviceAuthClaims{}
	if err := jwtToken.UnsafeClaimsWithoutVerification(&claims); err != nil {
		return "", rejectNamed(errBadJwt, "failed to parse token", err)
	}
	if len(claims.Audience) != 1 {
		return "", rejectNamed(errBadJwtAudience, "invalid aud claim", nil)
	}
	audienceDID, _, _ := strings.Cut(claims.Audience[0], "#")
	if audienceDID != p.instanceDID.String() {
		return "", rejectNamed(errBadJwtAudience, "token is not addressed to this host", nil)
	}
	if claims.Lxm != nsid.String() {
		return "", rejectNamed(errBadJwtLexiconMethod, "token is for another method", nil)
	}
	issuerDID, _, _ := strings.Cut(claims.Issuer, "#")
	iss, err := syntax.ParseDID(issuerDID)
	if err != nil {
		return "", rejectNamed(errBadJwtIss, "invalid iss claim", err)
	}
	issuer, err := p.dir.LookupDID(ctx, iss)
	if err != nil {
		return "", rejectNamed(errBadJwtIss, "failed to resolve iss", err)
	}
	if _, err := issuer.PublicKey(); err != nil {
		return "", rejectNamed(errBadJwtIss, "iss has no signing key", err)
	}

	// The audience is the token's own aud claim, checked above, which
	// satisfies the validator's own (non-optional) aud check.
	validator := &auth.ServiceAuthValidator{Dir: p.dir, Audience: claims.Audience[0]}
	did, err := validator.Validate(ctx, token, &nsid)
	if err != nil {
		return "", rejectNamed(errBadJwt, "failed to validate token", err)
	}
	return did, nil
}

func (p *AtprotoServiceAuthMethod) ValidateRaw(
	ctx context.Context,
	token string,
	scopes ...string,
) (*CredentialInfo, bool, error) {
	validator := &auth.ServiceAuthValidator{Dir: p.dir}
	did, err := validator.Validate(ctx, token, nil)
	if err != nil {
		return nil, false, err
	}
	return &CredentialInfo{
		Subject: did,
		Method:  ValidatorMethodServiceAuth,
	}, true, nil
}
