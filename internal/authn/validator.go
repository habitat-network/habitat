package authn

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
	"github.com/habitat-network/habitat/internal/utils"
)

type ValidatorMethod int

const (
	// ValidatorMethodNone is the zero value, so a CredentialInfo whose Method
	// forgot to set it reads as "unknown" rather than silently as OAuth.
	ValidatorMethodNone ValidatorMethod = iota
	ValidatorMethodOAuth
	ValidatorMethodServiceAuth
	ValidatorMethodSpaceCredential
)

// String names the method, as recorded on request spans.
func (m ValidatorMethod) String() string {
	switch m {
	case ValidatorMethodOAuth:
		return "oauth"
	case ValidatorMethodServiceAuth:
		return "service_auth"
	case ValidatorMethodSpaceCredential:
		return "space_credential"
	}
	return "none"
}

type RequestValidator interface {
	Request(options ...utils.Opt[EndpointOptions]) Validator
}

// SpaceRoleValidator checks relationship roles, for relationspace's own
// methods. [perms.Store] implements it.
type SpaceRoleValidator interface {
	CheckUserHasSpaceRole(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) (bool, error)
}

// SpaceAuthorizer decides access to a space under its policy.
// [spacepolicy.Enforcer] implements it.
type SpaceAuthorizer interface {
	Authorize(ctx context.Context, req spacepolicy.Request) (spacepolicy.Decision, error)
}

type validator struct {
	oauth           Method
	serviceAuth     Method
	spaceCredential *SpaceCredentialAuthMethod
	srv             SpaceRoleValidator
	authorizer      SpaceAuthorizer
}

func NewValidator(
	oauth Method,
	serviceAuth Method,
	spaceCredential *SpaceCredentialAuthMethod,
	srv SpaceRoleValidator,
	authorizer SpaceAuthorizer,
) *validator {
	return &validator{
		oauth:           oauth,
		serviceAuth:     serviceAuth,
		spaceCredential: spaceCredential,
		srv:             srv,
		authorizer:      authorizer,
	}
}

func (v *validator) Request(
	opts ...utils.Opt[EndpointOptions],
) Validator {
	r := utils.ResolveOptions(EndpointOptions{v: v}, opts)
	return &r
}

func WithMethods(authMethods ...ValidatorMethod) utils.Opt[EndpointOptions] {
	return func(rv *EndpointOptions) {
		rv.authMethods = authMethods
	}
}

// WithSpace requires the caller to be allowed action on space by the space's
// policy. A space credential only reads.
func WithSpace(
	space habitat_syntax.SpaceURI,
	action spacepolicy.Action,
) utils.Opt[EndpointOptions] {
	return func(rv *EndpointOptions) {
		rv.space = space
		rv.action = action
		rv.role = ""
	}
}

// WithSpaceRole requires the caller to hold the relationship role on space.
// It is for relationspace's own methods, which administer those roles; every
// other endpoint uses [WithSpace]. A space credential only satisfies
// SpaceRoleReader.
func WithSpaceRole(
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) utils.Opt[EndpointOptions] {
	return func(rv *EndpointOptions) {
		rv.space = space
		rv.role = role
		rv.action = spacepolicy.ActionRead
		if role != habitat_syntax.SpaceRoleReader {
			rv.action = spacepolicy.ActionWrite
		}
	}
}

type EndpointOptions struct {
	v           *validator
	authMethods []ValidatorMethod
	space       habitat_syntax.SpaceURI
	action      spacepolicy.Action
	// role, when set, is checked against the relationship store instead of
	// the space's policy.
	role habitat_syntax.SpaceRole
}

func (rv *EndpointOptions) getMethod(method ValidatorMethod) Method {
	switch method {
	case ValidatorMethodOAuth:
		return rv.v.oauth
	case ValidatorMethodServiceAuth:
		return rv.v.serviceAuth
	case ValidatorMethodSpaceCredential:
		return rv.v.spaceCredential
	}
	return nil
}

func (rv *EndpointOptions) Validate(
	w http.ResponseWriter,
	r *http.Request,
	scopes ...string,
) (*CredentialInfo, bool) {
	ctx := r.Context()
	for _, vm := range rv.authMethods {
		m := rv.getMethod(vm)
		if !m.CanHandle(r) {
			continue
		}
		credInfo, ok := m.Validate(w, r)
		if !ok {
			return nil, false
		}
		if rv.space != "" {
			if credInfo.Space != "" {
				if rv.action != spacepolicy.ActionRead {
					httpx.WriteUnauthorized(ctx, w, "space token can only read", nil)
					return nil, false
				}
				if credInfo.Space != rv.space {
					httpx.WriteUnauthorized(ctx, w, "space credential mismatch", nil)
					return nil, false
				}
			} else if credInfo.Subject != "" {
				authz, err := rv.authorize(ctx, credInfo.Subject)
				if errors.Is(err, spaces.ErrSpaceNotFound) ||
					errors.Is(err, spacepolicy.ErrSpaceDeleted) {
					httpx.WriteSpaceNotFound(ctx, w, err)
					return nil, false
				} else if err != nil {
					httpx.WriteServerError(ctx, w, fmt.Errorf("check space access: %w", err))
					return nil, false
				}
				if !authz {
					httpx.WriteSpaceNotFound(ctx, w, fmt.Errorf("not a member"))
					return nil, false
				}
			}
		}
		annotateSpan(trace.SpanFromContext(ctx), credInfo)
		return credInfo, true
	}
	httpx.WriteUnauthorized(ctx, w, "no supported auth method", nil)
	return nil, false
}

// authorize reports whether subject may access the endpoint's space.
func (rv *EndpointOptions) authorize(ctx context.Context, subject syntax.DID) (bool, error) {
	if rv.role != "" {
		return rv.v.srv.CheckUserHasSpaceRole(ctx, subject, rv.space, rv.role)
	}
	decision, err := rv.v.authorizer.Authorize(ctx, spacepolicy.Request{
		Space:  rv.space,
		Actor:  spacepolicy.UserActor{DID: subject},
		Action: rv.action,
	})
	return decision.Allowed, err
}

// annotateSpan records who a request authenticated as on its span, so its
// trace can be found by the calling user or space credential.
func annotateSpan(span trace.Span, cred *CredentialInfo) {
	attrs := []attribute.KeyValue{telemetry.AuthMethodKey.String(cred.Method.String())}
	if cred.Subject != "" {
		attrs = append(attrs, telemetry.EndUser(cred.Subject))
	}
	if cred.Space != "" {
		attrs = append(attrs, telemetry.Space(cred.Space))
	}
	span.SetAttributes(attrs...)
}
