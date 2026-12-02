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

func NewServiceAuthMethod(
	directory identity.Directory,
	legacyDID syntax.DID,
	serviceEndpoint string,
) *AtprotoServiceAuthMethod {
	return &AtprotoServiceAuthMethod{
		dir:             directory,
		serviceEndpoint: serviceEndpoint,
		legacyDID:       legacyDID,
	}
}

type AtprotoServiceAuthMethod struct {
	dir             identity.Directory
	serviceEndpoint string
	legacyDID       syntax.DID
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

// verify checks r's service auth token: that it is addressed to this
// instance, for the method r calls, and signed by its issuer, whose DID it
// returns. A token that fails is a rejection.
func (p *AtprotoServiceAuthMethod) verify(r *http.Request) (syntax.DID, error) {
	ctx := r.Context()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	_, nsidStr, _ := strings.Cut(r.URL.Path, "/xrpc/")
	nsid, err := syntax.ParseNSID(nsidStr)
	if err != nil {
		return "", reject(rejectUnauthorized, "failed to parse nsid", err)
	}
	jwtToken, err := jwt.ParseSigned(token)
	if err != nil {
		return "", reject(rejectUnauthorized, "failed to parse token", err)
	}
	claims := jwt.Claims{}
	if err := jwtToken.UnsafeClaimsWithoutVerification(&claims); err != nil {
		return "", reject(rejectUnauthorized, "failed to parse token", err)
	}
	if len(claims.Audience) != 1 {
		return "", reject(rejectUnauthorized, "invalid aud claim", nil)
	}
	audienceDIDStr, audienceService, found := strings.Cut(claims.Audience[0], "#")
	audienceDID, err := syntax.ParseDID(audienceDIDStr)
	if err != nil {
		return "", reject(rejectUnauthorized, "invalid aud did", err)
	}
	if !found {
		// A bare DID is what a PDS puts in the token when it proxies a call
		// (Atproto-Proxy: <did>#atgrp): the instance's own DID, or an org
		// it hosts, whose #atgrp service is this instance. An identity whose
		// DID document still names the older #habitat service (a PLC account
		// onboarded before the rename) is accepted the same way.
		if audienceDID != p.legacyDID {
			audienceID, err := p.dir.LookupDID(ctx, audienceDID)
			if err != nil {
				return "", reject(rejectUnauthorized, "failed to lookup audience", err)
			}
			ep := audienceID.GetServiceEndpoint("atgrp")
			if ep == "" {
				ep = audienceID.GetServiceEndpoint("habitat")
			}
			if p.serviceEndpoint != ep {
				return "", reject(rejectUnauthorized, "invalid aud claim", nil)
			}
		}
	} else {
		audienceID, err := p.dir.LookupDID(ctx, audienceDID)
		if err != nil {
			return "", reject(rejectUnauthorized, "failed to lookup audience", err)
		}
		if p.serviceEndpoint != audienceID.GetServiceEndpoint(audienceService) {
			return "", reject(rejectUnauthorized, "unexpected service endpoint", nil)
		}
	}

	// Audience is set to the token's own aud claim: we've already checked above
	// that it's either the legacy DID or resolves to our serviceEndpoint, so this
	// just satisfies the validator's own (non-optional) aud check.
	validator := &auth.ServiceAuthValidator{Dir: p.dir, Audience: claims.Audience[0]}
	did, err := validator.Validate(ctx, token, &nsid)
	if err != nil {
		return "", reject(rejectUnauthorized, "failed to validate token", err)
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
