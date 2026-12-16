package memberspace_test

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	reader  = syntax.DID("did:plc:reader")
	writer  = syntax.DID("did:plc:writer")
	blocked = syntax.DID("did:plc:blocked") // on the list with no access
	other   = syntax.DID("did:plc:other")
)

var space = habitat_syntax.ConstructSpaceURI("did:plc:owner", "com.example.forum", "self")

type fakeMembers map[syntax.DID]memberspace.Member

func (f fakeMembers) GetMember(
	_ context.Context,
	_ habitat_syntax.SpaceURI,
	did syntax.DID,
) (memberspace.Member, bool, error) {
	m, ok := f[did]
	return m, ok, nil
}

// InTx implements [memberspace.Members]. The fake has no transactions.
func (f fakeMembers) InTx(*gorm.DB) memberspace.Members { return f }

func (f fakeMembers) ListMembers(
	context.Context,
	habitat_syntax.SpaceURI,
) ([]memberspace.Entry, error) {
	var entries []memberspace.Entry
	for did, m := range f {
		entries = append(entries, memberspace.Entry{DID: did, Member: m})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].DID < entries[j].DID })
	return entries, nil
}

var members = fakeMembers{
	reader:  {Read: true},
	writer:  {Read: true, Write: true},
	blocked: {},
}

func parse(t *testing.T, raw string) spacepolicy.Config {
	t.Helper()
	cfg, err := memberspace.New(members, spacepolicy.NoHooks{}).Parse(json.RawMessage(raw))
	require.NoError(t, err)
	return cfg
}

func TestParse(t *testing.T) {
	cfg := parse(t, `{"$type":"com.atproto.memberspace.policy","publicRead":true,
		"allowedApps":["https://app.example"],"unlisted":true}`)
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.JSONEq(t, `{"$type":"com.atproto.memberspace.policy","publicRead":true,
		"allowedApps":["https://app.example"]}`, string(raw), "unknown fields are dropped")

	_, err = memberspace.New(members, spacepolicy.NoHooks{}).Parse(json.RawMessage(`[1]`))
	require.ErrorIs(t, err, spacepolicy.ErrInvalidPolicy)
}

func TestCheck(t *testing.T) {
	app := spacepolicy.ClientID("https://app.example")
	otherApp := spacepolicy.ClientID("https://other.example")
	const (
		private     = `{"$type":"com.atproto.memberspace.policy"}`
		public      = `{"$type":"com.atproto.memberspace.policy","publicRead":true,"publicWrite":true}`
		allowedApps = `{"$type":"com.atproto.memberspace.policy","publicRead":true,
			"allowedApps":["https://app.example"]}`
	)
	user := func(did syntax.DID) spacepolicy.Actor { return spacepolicy.UserActor{DID: did} }
	tests := []struct {
		name   string
		policy string
		actor  spacepolicy.Actor
		action spacepolicy.Action
		client *spacepolicy.ClientID
		want   spacepolicy.Decision
	}{
		{"reader reads", private, user(reader), spacepolicy.ActionRead, nil, spacepolicy.Allow()},
		{"reader can't write", private, user(reader), spacepolicy.ActionWrite, nil,
			spacepolicy.Deny(spacepolicy.DenyNotMember)},
		{"writer writes", private, user(writer), spacepolicy.ActionWrite, nil, spacepolicy.Allow()},
		{"non-member can't read", private, user(other), spacepolicy.ActionRead, nil,
			spacepolicy.Deny(spacepolicy.DenyNotMember)},
		{"anonymous can't read", private, spacepolicy.AnonymousActor{}, spacepolicy.ActionRead, nil,
			spacepolicy.Deny(spacepolicy.DenyNotMember)},
		{"members can't manage", private, user(writer), spacepolicy.ActionManage, nil,
			spacepolicy.Deny(spacepolicy.DenyNotMember)},
		{"publicRead lets anonymous read", public, spacepolicy.AnonymousActor{},
			spacepolicy.ActionRead, nil, spacepolicy.Allow()},
		{"publicWrite tracks non-members", public, user(other), spacepolicy.ActionWrite, nil,
			spacepolicy.Allow()},
		{"publicWrite skips members with write false", public, user(blocked),
			spacepolicy.ActionWrite, nil, spacepolicy.Deny(spacepolicy.DenyNotMember)},
		{"publicWrite doesn't cover anonymous", public, spacepolicy.AnonymousActor{},
			spacepolicy.ActionWrite, nil, spacepolicy.Deny(spacepolicy.DenyNotMember)},
		{"allowedApps admits a listed app", allowedApps, spacepolicy.AnonymousActor{},
			spacepolicy.ActionRead, &app, spacepolicy.Allow()},
		{"allowedApps refuses another app", allowedApps, spacepolicy.AnonymousActor{},
			spacepolicy.ActionRead, &otherApp, spacepolicy.Deny(spacepolicy.DenyAppNotAuthorized)},
		{"allowedApps requires an attested app", allowedApps, user(reader),
			spacepolicy.ActionRead, nil, spacepolicy.Deny(spacepolicy.DenyAppNotAuthorized)},
		{"non-members are refused before the app is checked",
			`{"$type":"com.atproto.memberspace.policy","allowedApps":["https://app.example"]}`,
			user(other), spacepolicy.ActionRead, nil, spacepolicy.Deny(spacepolicy.DenyNotMember)},
		{"members of a private space still need a listed app",
			`{"$type":"com.atproto.memberspace.policy","allowedApps":["https://app.example"]}`,
			user(reader), spacepolicy.ActionRead, &otherApp,
			spacepolicy.Deny(spacepolicy.DenyAppNotAuthorized)},
		{"allowedApps doesn't apply to writes",
			`{"$type":"com.atproto.memberspace.policy","allowedApps":["https://app.example"]}`,
			user(writer), spacepolicy.ActionWrite, nil, spacepolicy.Allow()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parse(t, tt.policy).Check(t.Context(), spacepolicy.Request{
				Space: space, Actor: tt.actor, Action: tt.action, Client: tt.client,
			})
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestType(t *testing.T) {
	p := memberspace.New(members, spacepolicy.NoHooks{})
	require.Equal(t, memberspace.Type, p.Type())
	cfg, err := p.Parse(json.RawMessage(`{"$type":"com.atproto.memberspace.policy"}`))
	require.NoError(t, err)
	require.Equal(t, memberspace.Type, cfg.Type())
}

func TestReadersListsMembersWithRead(t *testing.T) {
	got, err := parse(t, `{"$type":"com.atproto.memberspace.policy"}`).Readers(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, spacepolicy.Audience{Users: []syntax.DID{reader, writer}}, got)

	got, err = parse(t, `{"$type":"com.atproto.memberspace.policy","publicRead":true}`).
		Readers(t.Context(), space)
	require.NoError(t, err)
	require.Equal(t, spacepolicy.Audience{Public: true}, got)
}
