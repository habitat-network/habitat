package spacepolicy_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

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
	// public: anyone reads.
	public bool
}

func (p allowPolicy) Type() syntax.NSID { return p.typ }

func (p allowPolicy) Parse(raw json.RawMessage) (spacepolicy.Config, error) {
	var body struct {
		Allow  []spacepolicy.Action `json:"allow"`
		Public bool                 `json:"public"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	cfg := allowConfig{
		typ:    p.typ,
		allow:  map[spacepolicy.Action]bool{},
		seen:   &[]spacepolicy.Request{},
		public: body.Public,
	}
	for _, a := range body.Allow {
		cfg.allow[a] = true
	}
	return cfg, nil
}

func (c allowConfig) Type() syntax.NSID { return c.typ }

func (c allowConfig) Readers(
	context.Context,
	habitat_syntax.SpaceURI,
) (spacepolicy.Audience, error) {
	return spacepolicy.Audience{Public: c.public, Users: []syntax.DID{"did:plc:reader"}}, nil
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
		relationspace.New(nil),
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

// fakeGate is a Gate with fixed answers that records its calls.
type fakeGate struct {
	blocked, closed bool
	// blockedDIDs, when set, blocks only these accounts, not everyone.
	blockedDIDs  map[syntax.DID]bool
	err          error
	blockedCalls int
	// amongCalls counts BlockedAmong calls.
	amongCalls int
	// publicRoles, when set, are the roles the gate admits in place of the
	// public.
	publicRoles []string
}

func (g *fakeGate) PublicReaders(
	context.Context, habitat_syntax.SpaceURI,
) ([]string, bool, error) {
	return g.publicRoles, g.publicRoles != nil, g.err
}

func (g *fakeGate) Blocked(
	_ context.Context, _ habitat_syntax.SpaceURI, actor spacepolicy.Actor,
) (bool, error) {
	g.blockedCalls++
	if did, ok := actor.Account(); ok && g.blockedDIDs != nil {
		return g.blockedDIDs[did], g.err
	}
	return g.blocked, g.err
}

func (g *fakeGate) Closed(context.Context, habitat_syntax.SpaceURI) (bool, error) {
	return g.closed, g.err
}

func (g *fakeGate) BlockedAmong(
	_ context.Context, _ habitat_syntax.SpaceURI, users []syntax.DID,
) (map[syntax.DID]bool, error) {
	g.amongCalls++
	if g.err != nil {
		return nil, g.err
	}
	blocked := map[syntax.DID]bool{}
	for _, did := range users {
		if g.blocked || g.blockedDIDs[did] {
			blocked[did] = true
		}
	}
	return blocked, nil
}

func gatedEnforcer(t *testing.T, g spacepolicy.Gate) *spacepolicy.Enforcer {
	t.Helper()
	src := fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{
		space: json.RawMessage(`{"$type":"com.example.test.policy","allow":[0]}`),
	}}
	return newEnforcer(t, src).WithGate(g)
}

func readRequest(did syntax.DID) spacepolicy.Request {
	return spacepolicy.Request{
		Space:  space,
		Actor:  spacepolicy.UserActor{DID: did},
		Action: spacepolicy.ActionRead,
	}
}

func TestAuthorizeGateBlocks(t *testing.T) {
	e := gatedEnforcer(t, &fakeGate{blocked: true})
	d, err := e.Authorize(t.Context(), readRequest(alice))
	require.NoError(t, err)
	require.False(t, d.Allowed)
	require.Equal(t, spacepolicy.DenyGated, d.Reason)
}

func TestAuthorizeGateSkipsAuthority(t *testing.T) {
	g := &fakeGate{blocked: true}
	e := gatedEnforcer(t, g)
	d, err := e.Authorize(t.Context(), readRequest(authority))
	require.NoError(t, err)
	require.True(t, d.Allowed)
	require.Zero(t, g.blockedCalls)
}

func TestAuthorizeGateErrorFailsClosed(t *testing.T) {
	e := gatedEnforcer(t, &fakeGate{err: errors.New("boom")})
	d, err := e.Authorize(t.Context(), readRequest(alice))
	require.Error(t, err)
	require.False(t, d.Allowed)
}

func TestAuthorizeGateAllowingFallsThroughToPolicy(t *testing.T) {
	e := gatedEnforcer(t, &fakeGate{})
	d, err := e.Authorize(t.Context(), readRequest(alice))
	require.NoError(t, err)
	require.True(t, d.Allowed)
}

func TestReadersClosedIsAuthorityOnly(t *testing.T) {
	e := gatedEnforcer(t, &fakeGate{closed: true})
	a, err := e.Readers(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, spacepolicy.Audience{Users: []syntax.DID{authority}}, a)
}

func TestReadersOpenGateKeepsAudience(t *testing.T) {
	e := gatedEnforcer(t, &fakeGate{})
	a, err := e.Readers(t.Context(), space)
	require.NoError(t, err)
	require.Contains(t, a.Users, syntax.DID("did:plc:reader"))
}

func TestReadersGateErrorFailsClosed(t *testing.T) {
	e := gatedEnforcer(t, &fakeGate{err: errors.New("boom")})
	_, err := e.Readers(t.Context(), space)
	require.Error(t, err)
}

func TestReadersDropsAudienceTheGateBlocks(t *testing.T) {
	reader := syntax.DID("did:plc:reader")
	e := gatedEnforcer(t, &fakeGate{blockedDIDs: map[syntax.DID]bool{reader: true}})
	a, err := e.Readers(t.Context(), space)
	require.NoError(t, err)
	require.NotContains(t, a.Users, reader)
	require.Contains(t, a.Users, authority, "the authority is never gated")
}

func TestReadersAsksTheGateOnceForTheWholeAudience(t *testing.T) {
	g := &fakeGate{blockedDIDs: map[syntax.DID]bool{"did:plc:reader": true}}
	e := gatedEnforcer(t, g)
	_, err := e.Readers(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, 1, g.amongCalls)
	require.Zero(t, g.blockedCalls, "no per-user question")
}

func TestGated(t *testing.T) {
	ctx := t.Context()
	g := &fakeGate{blockedDIDs: map[syntax.DID]bool{alice: true, authority: true}}
	e := gatedEnforcer(t, g)

	blocked, err := e.Gated(ctx, space, alice)
	require.NoError(t, err)
	require.True(t, blocked)
	blocked, err = e.Gated(ctx, space, "did:plc:reader")
	require.NoError(t, err)
	require.False(t, blocked)
	blocked, err = e.Gated(ctx, space, authority)
	require.NoError(t, err)
	require.False(t, blocked, "the authority is never gated")

	kept, err := e.Ungated(ctx, space, []syntax.DID{alice, "did:plc:reader", authority})
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{"did:plc:reader", authority}, kept)

	ungated := newEnforcer(t, fakeSource{})
	blocked, err = ungated.Gated(ctx, space, alice)
	require.NoError(t, err)
	require.False(t, blocked, "with no gate nobody is gated")
	kept, err = ungated.Ungated(ctx, space, []syntax.DID{alice})
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{alice}, kept)

	_, err = gatedEnforcer(t, &fakeGate{err: errors.New("boom")}).Gated(ctx, space, alice)
	require.Error(t, err, "a gate error fails closed")
}

func TestReadersNarrowsThePublicToTheRolesTheGateAdmits(t *testing.T) {
	src := fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{
		space: json.RawMessage(`{"$type":"com.example.test.policy","public":true}`),
	}}
	a, err := newEnforcer(t, src).WithGate(&fakeGate{}).Readers(t.Context(), space)
	require.NoError(t, err)
	require.True(t, a.Public, "a gate that does not narrow leaves the public")

	g := &fakeGate{publicRoles: []string{"member"}}
	a, err = newEnforcer(t, src).WithGate(g).Readers(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, spacepolicy.Audience{
		Users: []syntax.DID{"did:plc:reader", authority}, Roles: []string{"member"},
	}, a)

	_, err = newEnforcer(t, src).WithGate(&fakeGate{err: errors.New("boom")}).
		Readers(t.Context(), space)
	require.Error(t, err, "a gate error fails closed")
}

// identitySpace is a group's identity space whose stored policy lets anyone
// do anything, as one stored with the old admin read grant would let admins
// read.
var identitySpace = habitat_syntax.ConstructSpaceURI(
	authority, habitat_syntax.IdentitySpaceType, "self",
)

// bridgedSpace is a bridge space type with the same open policy.
var bridgedSpace = habitat_syntax.ConstructSpaceURI(
	authority, "network.habitat.bridge.fake.room", "room",
)

func openSource() fakeSource {
	open := json.RawMessage(`{"$type":"com.example.test.policy","allow":[0,1,2],"public":true}`)
	return fakeSource{raw: map[habitat_syntax.SpaceURI]json.RawMessage{
		identitySpace: open, bridgedSpace: open,
	}}
}

// Only the host, as the space's authority, reads or writes an identity
// space: whatever its stored policy grants, every other actor is denied.
func TestAuthorizeIdentitySpaceIsHostOnly(t *testing.T) {
	e := newEnforcer(t, openSource())
	actors := []spacepolicy.Actor{
		spacepolicy.UserActor{DID: alice}, spacepolicy.AnonymousActor{},
	}
	for _, action := range []spacepolicy.Action{
		spacepolicy.ActionRead, spacepolicy.ActionWrite, spacepolicy.ActionManage,
	} {
		for _, actor := range actors {
			d, err := e.Authorize(t.Context(), spacepolicy.Request{
				Space: identitySpace, Actor: actor, Action: action,
			})
			require.NoError(t, err)
			require.False(t, d.Allowed, "%v %s", actor, action)
			require.Equal(t, spacepolicy.DenyHostOnly, d.Reason)
		}
		d, err := e.Authorize(t.Context(), spacepolicy.Request{
			Space: identitySpace, Actor: spacepolicy.UserActor{DID: authority}, Action: action,
		})
		require.NoError(t, err)
		require.True(t, d.Allowed, "the authority %s", action)

		// A bridge space type is decided by its policy as before.
		d, err = e.Authorize(t.Context(), spacepolicy.Request{
			Space: bridgedSpace, Actor: spacepolicy.UserActor{DID: alice}, Action: action,
		})
		require.NoError(t, err)
		require.True(t, d.Allowed, "bridged %s", action)
	}
}

// Read paths that answer without Authorize see the same rule: the identity
// space's only reader is its authority, and everyone else is gated, gate or
// no gate.
func TestIdentitySpaceReadersAndGatedAreHostOnly(t *testing.T) {
	ctx := t.Context()
	for name, e := range map[string]*spacepolicy.Enforcer{
		"no gate":   newEnforcer(t, openSource()),
		"open gate": newEnforcer(t, openSource()).WithGate(&fakeGate{}),
	} {
		a, err := e.Readers(ctx, identitySpace)
		require.NoError(t, err, name)
		require.Equal(t, spacepolicy.Audience{Users: []syntax.DID{authority}}, a, name)

		blocked, err := e.Gated(ctx, identitySpace, alice)
		require.NoError(t, err, name)
		require.True(t, blocked, name)
		blocked, err = e.Gated(ctx, identitySpace, authority)
		require.NoError(t, err, name)
		require.False(t, blocked, name)
		kept, err := e.Ungated(ctx, identitySpace, []syntax.DID{alice, authority})
		require.NoError(t, err, name)
		require.Equal(t, []syntax.DID{authority}, kept, name)

		// A bridged space keeps its audience.
		a, err = e.Readers(ctx, bridgedSpace)
		require.NoError(t, err, name)
		require.True(t, a.Public, name)
		require.Contains(t, a.Users, syntax.DID("did:plc:reader"), name)
		blocked, err = e.Gated(ctx, bridgedSpace, alice)
		require.NoError(t, err, name)
		require.False(t, blocked, name)
	}
}
