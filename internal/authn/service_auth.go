package authn

import (
	"context"
	"net/http"
	"strings"

	"github.com/bluesky-social/indigo/atproto/auth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/go-jose/go-jose/v3/jwt"

	"github.com/habitat-network/habitat/internal/signedtoken"
)

// NewServiceAuthMethod accepts service auth addressed to this instance,
// instanceDID, served at serviceEndpoint. As the reference group host does,
// a call to the group host names the instance itself (aud instanceDID or
// instanceDID#<service>), never a group it hosts. The one exception is the
// instance acting as a hosted repo's PDS: a PDS reporting a write to a
// space's authority (com.atproto.space.notifyRepoUpdate) addresses it as
// <authority>#atproto_pds, which is accepted when that DID's atproto_pds
// endpoint is serviceEndpoint. The caller is the token's issuer, resolved
// through directory; the group a call is about is named in the request.
func NewServiceAuthMethod(
	directory identity.Directory,
	instanceDID syntax.DID,
	serviceEndpoint string,
) *AtprotoServiceAuthMethod {
	return &AtprotoServiceAuthMethod{
		dir:             directory,
		instanceDID:     instanceDID,
		serviceEndpoint: serviceEndpoint,
	}
}

type AtprotoServiceAuthMethod struct {
	dir             identity.Directory
	instanceDID     syntax.DID
	serviceEndpoint string
}

var _ Verifier = (*AtprotoServiceAuthMethod)(nil)

// serviceAuthToken returns the bearer token r presents, and whether there is one.
func serviceAuthToken(r *http.Request) (string, bool) {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimLeft(token, " "), found // RFC 7235 allows more than one
}

// CanHandle implements [Verifier].
func (p *AtprotoServiceAuthMethod) CanHandle(r *http.Request) bool {
	tokenStr, found := serviceAuthToken(r)
	if !found {
		return false
	}
	token, err := signedtoken.Parse(tokenStr)
	if err != nil {
		return false
	}
	return token.Headers[0].ExtraHeaders["typ"] == "JWT"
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
	token, found := serviceAuthToken(r)
	if !found || token == "" {
		return "", rejectNamed(errAuthMissing, "no service auth token", nil)
	}
	_, nsidStr, _ := strings.Cut(r.URL.Path, "/xrpc/")
	nsid, err := syntax.ParseNSID(nsidStr)
	if err != nil {
		return "", rejectNamed(errBadJwtLexiconMethod, "failed to parse nsid", err)
	}
	jwtToken, err := signedtoken.Parse(token)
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
	if !p.addressedHere(ctx, claims.Audience[0]) {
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
	// satisfies indigo's validator's own (non-optional) aud check.
	validator := &auth.ServiceAuthValidator{Dir: p.dir, Audience: claims.Audience[0]}
	did, err := validator.Validate(ctx, token, &nsid)
	if err != nil {
		return "", rejectNamed(errBadJwt, "failed to validate token", err)
	}
	return did, nil
}

// addressedHere reports whether aud names this instance: its own DID, with
// or without a service, or a repo whose PDS this instance is, addressed as
// <did>#atproto_pds (how a PDS reports a write to a space's authority).
func (p *AtprotoServiceAuthMethod) addressedHere(ctx context.Context, aud string) bool {
	audDID, service, _ := strings.Cut(aud, "#")
	if audDID == p.instanceDID.String() {
		return true
	}
	if service != "atproto_pds" {
		return false
	}
	did, err := syntax.ParseDID(audDID)
	if err != nil {
		return false
	}
	ident, err := p.dir.LookupDID(ctx, did)
	if err != nil {
		return false
	}
	return ident.GetServiceEndpoint(service) == p.serviceEndpoint
}
