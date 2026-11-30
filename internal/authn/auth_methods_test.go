package authn

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

func TestValidate(t *testing.T) {
	// Each Method sets CredentialInfo.Method itself, so a Method that forgets
	// leaves it at the zero value. That value must not be OAuth: endpoints
	// gate on it, and a service-auth credential reading as OAuth would skip
	// the checks that credential is subject to.
	require.Equal(t, ValidatorMethodNone, CredentialInfo{}.Method)
	require.NotEqual(t, ValidatorMethodOAuth, ValidatorMethodNone)

	r := httptest.NewRequest("GET", "/", http.NoBody)
	w := httptest.NewRecorder()
	r.Header.Set("Authorization", "foo")
	credInfo, ok := NewValidator(
		&testAuthMethod{expectedHeader: "foo"},
		nil,
		nil,
		nil,
		nil,
	).Request(WithMethods(ValidatorMethodOAuth)).Validate(w, r)
	require.True(t, ok)
	require.Equal(t, syntax.DID("did:web:test"), credInfo.Subject)

	w = httptest.NewRecorder()
	r.Header.Set("Authorization", "bar")
	_, ok = NewValidator(
		&testAuthMethod{expectedHeader: "bar", fail: true},
		nil,
		nil,
		nil,
		nil,
	).Request(WithMethods(ValidatorMethodOAuth)).Validate(w, r)
	require.False(t, ok)
	require.Equal(t, w.Result().StatusCode, http.StatusUnauthorized)

	w = httptest.NewRecorder()
	r.Header.Set("Authorization", "foo")
	_, ok = NewValidator(
		&testAuthMethod{expectedHeader: "bar"},
		nil,
		nil,
		nil,
		nil,
	).Request(WithMethods(ValidatorMethodOAuth)).Validate(w, r)
	require.False(t, ok)
}

type testAuthMethod struct {
	expectedHeader string
	fail           bool
}

// CanHandle implements [Method].
func (t *testAuthMethod) CanHandle(r *http.Request) bool {
	return r.Header.Get("Authorization") == t.expectedHeader
}

// Validate implements [Method].
func (t *testAuthMethod) Validate(
	w http.ResponseWriter,
	r *http.Request,
	scopes ...string,
) (*CredentialInfo, bool) {
	if t.fail {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, false
	}
	return &CredentialInfo{Subject: syntax.DID("did:web:test")}, true
}

type fakeAuthorizer struct {
	decision spacepolicy.Decision
	err      error
	seen     spacepolicy.Request
}

func (f *fakeAuthorizer) Authorize(
	_ context.Context,
	req spacepolicy.Request,
) (spacepolicy.Decision, error) {
	f.seen = req
	return f.decision, f.err
}

type fakeRoles struct {
	has  bool
	role habitat_syntax.SpaceRole
}

func (f *fakeRoles) CheckUserHasSpaceRole(
	_ context.Context,
	_ syntax.DID,
	_ habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) (bool, error) {
	f.role = role
	return f.has, nil
}

func TestValidatorChecksUserAccessToTheSpace(t *testing.T) {
	const space = habitat_syntax.SpaceURI("at://did:web:owner/space/com.test.space/abc")
	tests := []struct {
		name       string
		opt        func() utils.Opt[EndpointOptions]
		authorizer *fakeAuthorizer
		roles      *fakeRoles
		wantOK     bool
		wantStatus int
		wantAction spacepolicy.Action
		wantRole   habitat_syntax.SpaceRole
	}{
		{
			name:       "policy allows",
			opt:        func() utils.Opt[EndpointOptions] { return WithSpace(space, spacepolicy.ActionWrite) },
			authorizer: &fakeAuthorizer{decision: spacepolicy.Allow()},
			wantOK:     true,
			wantAction: spacepolicy.ActionWrite,
		},
		{
			name:       "policy denies",
			opt:        func() utils.Opt[EndpointOptions] { return WithSpace(space, spacepolicy.ActionRead) },
			authorizer: &fakeAuthorizer{decision: spacepolicy.Deny(spacepolicy.DenyNotMember)},
			wantStatus: http.StatusBadRequest,
			wantAction: spacepolicy.ActionRead,
		},
		{
			name:       "unknown space",
			opt:        func() utils.Opt[EndpointOptions] { return WithSpace(space, spacepolicy.ActionRead) },
			authorizer: &fakeAuthorizer{err: spaces.ErrSpaceNotFound},
			wantStatus: http.StatusBadRequest,
			wantAction: spacepolicy.ActionRead,
		},
		{
			name:       "deleted space",
			opt:        func() utils.Opt[EndpointOptions] { return WithSpace(space, spacepolicy.ActionRead) },
			authorizer: &fakeAuthorizer{err: spacepolicy.ErrSpaceDeleted},
			wantStatus: http.StatusBadRequest,
			wantAction: spacepolicy.ActionRead,
		},
		{
			name:       "authorizer fails",
			opt:        func() utils.Opt[EndpointOptions] { return WithSpace(space, spacepolicy.ActionRead) },
			authorizer: &fakeAuthorizer{err: errors.New("boom")},
			wantStatus: http.StatusInternalServerError,
			wantAction: spacepolicy.ActionRead,
		},
		{
			name: "role is checked against relationships",
			opt: func() utils.Opt[EndpointOptions] {
				return WithSpaceRole(space, habitat_syntax.SpaceRoleOwner)
			},
			authorizer: &fakeAuthorizer{},
			roles:      &fakeRoles{has: true},
			wantOK:     true,
			wantRole:   habitat_syntax.SpaceRoleOwner,
		},
		{
			name: "missing role",
			opt: func() utils.Opt[EndpointOptions] {
				return WithSpaceRole(space, habitat_syntax.SpaceRoleReader)
			},
			authorizer: &fakeAuthorizer{},
			roles:      &fakeRoles{},
			wantStatus: http.StatusBadRequest,
			wantRole:   habitat_syntax.SpaceRoleReader,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			roles := tt.roles
			if roles == nil {
				roles = &fakeRoles{}
			}
			r := httptest.NewRequest("GET", "/", http.NoBody)
			r.Header.Set("Authorization", "foo")
			w := httptest.NewRecorder()
			_, ok := NewValidator(
				&testAuthMethod{expectedHeader: "foo"}, nil, nil, roles, tt.authorizer,
			).Request(WithMethods(ValidatorMethodOAuth), tt.opt()).Validate(w, r)
			require.Equal(t, tt.wantOK, ok)
			if !tt.wantOK {
				require.Equal(t, tt.wantStatus, w.Result().StatusCode)
			}
			require.Equal(t, tt.wantAction, tt.authorizer.seen.Action)
			require.Equal(t, tt.wantRole, roles.role)
		})
	}
}
