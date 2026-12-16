package spacepolicy_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/personalspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	authority = syntax.DID("did:plc:authority")
	alice     = syntax.DID("did:plc:alice")
	testType  = syntax.NSID("com.example.test.policy")
)

var space = habitat_syntax.ConstructSpaceURI(authority, "com.example.space", "self")

// fakeSource is an in-memory PolicySource.
type fakeSource struct {
	raw     map[habitat_syntax.SpaceURI]json.RawMessage
	deleted map[habitat_syntax.SpaceURI]bool
}

func (f fakeSource) GetRawSpacePolicy(
	_ context.Context,
	uri habitat_syntax.SpaceURI,
) (json.RawMessage, error) {
	raw, ok := f.raw[uri]
	if !ok {
		return nil, spaces.ErrSpaceNotFound
	}
	return raw, nil
}

func (f fakeSource) IsSpaceDeleted(_ context.Context, uri habitat_syntax.SpaceURI) (bool, error) {
	return f.deleted[uri], nil
}

// allowPolicy allows exactly the actions named in its config.
type allowPolicy struct {
	spacepolicy.NoHooks
	typ syntax.NSID
}

type allowConfig struct {
	typ   syntax.NSID
	allow map[spacepolicy.Action]bool
	seen  *[]spacepolicy.Request
}

func (p allowPolicy) Type() syntax.NSID { return p.typ }

func (p allowPolicy) Parse(raw json.RawMessage) (spacepolicy.Config, error) {
	var body struct {
		Allow []spacepolicy.Action `json:"allow"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	cfg := allowConfig{
		typ:   p.typ,
		allow: map[spacepolicy.Action]bool{},
		seen:  &[]spacepolicy.Request{},
	}
	for _, a := range body.Allow {
		cfg.allow[a] = true
	}
	return cfg, nil
}

func (p allowPolicy) WithTx(*gorm.DB) spacepolicy.Policy { return p }

func (c allowConfig) Type() syntax.NSID { return c.typ }

func (c allowConfig) Grants(
	context.Context,
	habitat_syntax.SpaceURI,
) ([]spacepolicy.Grant, error) {
	return nil, nil
}

func (c allowConfig) Readers(
	context.Context,
	habitat_syntax.SpaceURI,
) (spacepolicy.Audience, error) {
	return spacepolicy.Audience{Users: []syntax.DID{"did:plc:reader"}}, nil
}

func (c allowConfig) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{"$type": c.typ})
}

func (c allowConfig) Check(
	_ context.Context,
	req spacepolicy.Request,
) (spacepolicy.Decision, error) {
	*c.seen = append(*c.seen, req)
	if c.allow[req.Action] {
		return spacepolicy.Allow(), nil
	}
	return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
}

func newEnforcer(t *testing.T, src fakeSource) *spacepolicy.Enforcer {
	t.Helper()
	reg, err := spacepolicy.NewRegistry(allowPolicy{typ: testType})
	require.NoError(t, err)
	return spacepolicy.NewEnforcer(src, reg, spacepolicy.SpaceOwnerAuthority{})
}

func TestNewRegistryRejectsDuplicates(t *testing.T) {
	_, err := spacepolicy.NewRegistry(allowPolicy{typ: testType}, allowPolicy{typ: testType})
	require.Error(t, err)
}

func TestRegistryParse(t *testing.T) {
	reg, err := spacepolicy.NewRegistry(allowPolicy{typ: testType})
	require.NoError(t, err)
	tests := []struct {
		name    string
		raw     string
		wantErr error
	}{
		{"known type", `{"$type":"com.example.test.policy"}`, nil},
		{"unknown type", `{"$type":"com.example.other"}`, spacepolicy.ErrUnsupportedPolicy},
		{"missing type", `{}`, spacepolicy.ErrInvalidPolicy},
		{"bad json", `[1]`, spacepolicy.ErrInvalidPolicy},
		{"empty", ``, spacepolicy.ErrInvalidPolicy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := reg.Parse(json.RawMessage(tt.raw))
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, testType, cfg.Type())
		})
	}
}

func TestAuthorize(t *testing.T) {
	readOnly := json.RawMessage(`{"$type":"com.example.test.policy","allow":[0]}`)
	tests := []struct {
		name    string
		src     fakeSource
		req     spacepolicy.Request
		want    spacepolicy.Decision
		wantErr error
	}{
		{
			name: "authority may do anything without consulting the policy",
			src:  fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{space: readOnly}},
			req: spacepolicy.Request{
				Space:  space,
				Actor:  spacepolicy.UserActor{DID: authority},
				Action: spacepolicy.ActionManage,
			},
			want: spacepolicy.Allow(),
		},
		{
			name: "policy allows",
			src:  fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{space: readOnly}},
			req: spacepolicy.Request{
				Space:  space,
				Actor:  spacepolicy.UserActor{DID: alice},
				Action: spacepolicy.ActionRead,
			},
			want: spacepolicy.Allow(),
		},
		{
			name: "policy denies",
			src:  fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{space: readOnly}},
			req: spacepolicy.Request{
				Space:  space,
				Actor:  spacepolicy.UserActor{DID: alice},
				Action: spacepolicy.ActionWrite,
			},
			want: spacepolicy.Deny(spacepolicy.DenyNotMember),
		},
		{
			name: "a space without a policy fails closed, even for the authority",
			src:  fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{space: nil}},
			req: spacepolicy.Request{
				Space:  space,
				Actor:  spacepolicy.UserActor{DID: authority},
				Action: spacepolicy.ActionRead,
			},
			wantErr: spacepolicy.ErrInvalidPolicy,
		},
		{
			name: "unknown stored policy fails closed",
			src: fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{
				space: json.RawMessage(`{"$type":"com.example.gone"}`),
			}},
			req: spacepolicy.Request{
				Space:  space,
				Actor:  spacepolicy.UserActor{DID: authority},
				Action: spacepolicy.ActionRead,
			},
			wantErr: spacepolicy.ErrUnsupportedPolicy,
		},
		{
			name: "missing space",
			src:  fakeSource{},
			req: spacepolicy.Request{
				Space:  space,
				Actor:  spacepolicy.UserActor{DID: authority},
				Action: spacepolicy.ActionRead,
			},
			wantErr: spaces.ErrSpaceNotFound,
		},
		{
			name: "deleted space",
			src: fakeSource{
				raw:     map[habitat_syntax.SpaceURI]json.RawMessage{},
				deleted: map[habitat_syntax.SpaceURI]bool{space: true},
			},
			req: spacepolicy.Request{
				Space:  space,
				Actor:  spacepolicy.UserActor{DID: authority},
				Action: spacepolicy.ActionRead,
			},
			wantErr: spacepolicy.ErrSpaceDeleted,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := newEnforcer(t, tt.src).Authorize(context.Background(), tt.req)
			if tt.wantErr != nil {
				require.True(t, errors.Is(err, tt.wantErr), "got %v", err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestAuthorizeRequiresActor(t *testing.T) {
	src := fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{
		space: json.RawMessage(`{"$type":"com.example.test.policy"}`),
	}}
	_, err := newEnforcer(t, src).Authorize(context.Background(), spacepolicy.Request{
		Space: space, Action: spacepolicy.ActionRead,
	})
	require.Error(t, err)
}

// The production dependencies satisfy the policies' interfaces.
var (
	_ spacepolicy.PolicySource  = (*spaces.Store)(nil)
	_ relationspace.RoleChecker = perms.Store(nil)
)

func TestAllPoliciesRegister(t *testing.T) {
	reg, err := spacepolicy.NewRegistry(
		personalspace.New(),
		memberspace.New(nil, spacepolicy.NoHooks{}),
		relationspace.New(nil, nil),
		atgrp.New(nil),
	)
	require.NoError(t, err)
	for _, typ := range []syntax.NSID{
		personalspace.Type, memberspace.Type, relationspace.Type, atgrp.Type,
	} {
		_, ok := reg.Lookup(typ)
		require.True(t, ok, typ)
	}
	_, err = reg.Parse(json.RawMessage(`{"$type":"com.atproto.managedspace.policy"}`))
	require.ErrorIs(t, err, spacepolicy.ErrUnsupportedPolicy, "managedspace isn't implemented yet")
}

func TestEnforcerReadersAddsTheAuthority(t *testing.T) {
	src := fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{
		space: json.RawMessage(`{"$type":"com.example.test.policy","allow":[0]}`),
	}}
	got, err := newEnforcer(t, src).Readers(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{"did:plc:reader", authority}, got.Users)

	_, err = newEnforcer(t, fakeSource{}).Readers(t.Context(), space)
	require.Error(t, err)
}
