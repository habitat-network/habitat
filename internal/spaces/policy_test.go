package spaces_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestParsePolicy(t *testing.T) {
	t.Run("empty is invalid: every space has a policy", func(t *testing.T) {
		for _, raw := range []json.RawMessage{nil, json.RawMessage("null")} {
			_, err := spaces.ParsePolicy(raw)
			require.ErrorIs(t, err, spaces.ErrInvalidPolicy)
		}
	})
	t.Run("memberspace keeps its configuration", func(t *testing.T) {
		p, err := spaces.ParsePolicy(json.RawMessage(
			`{"$type":"com.atproto.memberspace.policy","publicRead":true,"allowedApps":["a"]}`))
		require.NoError(t, err)
		require.True(t, p.PublicRead)
		require.Equal(t, []string{"a"}, p.AllowedApps)
	})
	t.Run("personalspace drops configuration", func(t *testing.T) {
		p, err := spaces.ParsePolicy(json.RawMessage(
			`{"$type":"com.atproto.personalspace.policy","publicRead":true}`))
		require.NoError(t, err)
		require.Equal(t, spaces.Policy{Type: spaces.PolicyPersonalSpace}, p)
	})
	t.Run("relationspace drops configuration", func(t *testing.T) {
		p, err := spaces.ParsePolicy(json.RawMessage(
			`{"$type":"network.habitat.relationspace.policy","publicRead":true}`))
		require.NoError(t, err)
		require.Equal(t, spaces.Policy{Type: spaces.PolicyRelationSpace}, p)
	})
	t.Run("managedspace keeps its managing app and publishPolicy", func(t *testing.T) {
		p, err := spaces.ParsePolicy(json.RawMessage(
			`{"$type":"com.atproto.managedspace.policy","managingApp":"did:web:x#svc",` +
				`"publishPolicy":true,"publicRead":true}`))
		require.NoError(t, err)
		require.Equal(t, spaces.Policy{
			Type: spaces.PolicyManagedSpace, ManagingApp: "did:web:x#svc", PublishPolicy: true,
		}, p)
	})
	t.Run("managedspace needs a did#serviceId managing app", func(t *testing.T) {
		for _, app := range []string{"", "did:web:x", "not-a-did#svc"} {
			_, err := spaces.ParsePolicy(json.RawMessage(
				`{"$type":"com.atproto.managedspace.policy","managingApp":"` + app + `"}`))
			require.ErrorIs(t, err, spaces.ErrInvalidPolicy, app)
		}
	})
	t.Run("unknown policies are unsupported", func(t *testing.T) {
		_, err := spaces.ParsePolicy(json.RawMessage(`{"$type":"com.example.other"}`))
		require.ErrorIs(t, err, spaces.ErrUnsupportedPolicy)
	})
	t.Run("missing type or bad json is invalid", func(t *testing.T) {
		for _, raw := range []string{`{}`, `[1]`} {
			_, err := spaces.ParsePolicy(json.RawMessage(raw))
			require.ErrorIs(t, err, spaces.ErrInvalidPolicy)
		}
	})
}

func TestAtgrpPolicyParse(t *testing.T) {
	const valid = `{
		"$type":"org.atgrp.policy","publicRead":true,"unlisted":true,
		"grants":[{"role":"member","read":true,"write":true,"permissions":["space:*?manage=delete"]}]
	}`
	policy, err := spaces.ParsePolicy(json.RawMessage(valid))
	require.NoError(t, err)
	require.Equal(t, spaces.Policy{
		Type: spaces.PolicyAtgrp, PublicRead: true, Unlisted: true,
		Grants: []spaces.AtgrpGrant{{
			Role: "member", Read: true, Write: true, Permissions: []string{"space:*?manage=delete"},
		}},
	}, policy)
	raw, err := json.Marshal(policy)
	require.NoError(t, err)
	require.JSONEq(t, valid, string(raw))

	empty, err := json.Marshal(spaces.Policy{Type: spaces.PolicyAtgrp})
	require.NoError(t, err)
	require.JSONEq(t, `{"$type":"org.atgrp.policy","grants":[]}`, string(empty))

	for _, raw := range []string{
		`{"$type":"org.atgrp.policy"}`,
		`{"$type":"org.atgrp.policy","grants":null}`,
		`{"$type":"org.atgrp.policy","grants":[null]}`,
		`{"$type":"org.atgrp.policy","grants":[{"role":"a/b"}]}`,
		`{"$type":"org.atgrp.policy","grants":[{"role":"member"},{"role":"member"}]}`,
		`{"$type":"org.atgrp.policy","grants":[{"role":"member","permissions":[""]}]}`,
		`{"$type":"org.atgrp.policy","grants":[{"role":"member","permissions":["` + strings.Repeat("x", 2001) + `"]}]}`,
		`{"$type":"org.atgrp.policy","grants":[{"role":"member","permissions":[` + strings.Repeat(`"x",`, 100) + `"x"]}]}`,
		`{"$type":"org.atgrp.policy","grants":[` + strings.Repeat(`{"role":"member"},`, 100) + `{"role":"member"}]}`,
	} {
		_, err := spaces.ParsePolicy(json.RawMessage(raw))
		require.ErrorIs(t, err, spaces.ErrInvalidPolicy)
	}
}

func TestSetGroupSpacePolicy(t *testing.T) {
	ctx := t.Context()
	db := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	meta, err := s.CreateSpace(
		ctx,
		orgID,
		habitat_syntax.AtgrpMetaSpaceType,
		"self",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	members, err := s.CreateSpace(
		ctx,
		orgID,
		habitat_syntax.AtgrpMembersSpaceType,
		"self",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	modality, err := s.CreateSpace(
		ctx,
		orgID,
		syntax.NSID("com.example.modality"),
		"self",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	private := spaces.Policy{
		Type: spaces.PolicyAtgrp, Unlisted: true,
		Grants: []spaces.AtgrpGrant{{Role: "member", Read: true}},
	}
	require.ErrorIs(t, s.SetSpacePolicy(ctx, modality, private), spaces.ErrUnsupportedPolicy)
	for _, space := range []habitat_syntax.SpaceURI{meta, members, modality} {
		require.NoError(t, spaces.SetGroupSpacePolicy(ctx, s, space, private))
		policy, err := s.GetSpacePolicy(ctx, space)
		require.NoError(t, err)
		require.Equal(t, space == modality, policy.Unlisted)
		require.ErrorIs(
			t,
			s.SetSpacePolicy(ctx, space, spaces.Policy{Type: spaces.PolicyMemberSpace}),
			spaces.ErrUnsupportedPolicy,
		)
		record, err := s.GetRecord(ctx, space, orgID, habitat_syntax.SpacePolicyCollection, "self")
		require.NoError(t, err)
		require.Equal(t, "com.atproto.space.policy", record.Value["$type"])
		raw, err := json.Marshal(record.Value["policy"])
		require.NoError(t, err)
		published, err := spaces.ParsePolicy(raw)
		require.NoError(t, err)
		require.Equal(t, policy, published)
	}

	rollback := errors.New("rollback policy update")
	err = db.Transaction(func(tx *gorm.DB) error {
		s := s.WithTx(tx)
		public := private
		public.PublicRead = true
		require.NoError(t, spaces.SetGroupSpacePolicy(ctx, s, modality, public))
		policy, err := s.GetSpacePolicy(ctx, modality)
		require.NoError(t, err)
		require.True(t, policy.PublicRead)
		return rollback
	})
	require.ErrorIs(t, err, rollback)
	policy, err := s.GetSpacePolicy(ctx, modality)
	require.NoError(t, err)
	require.Equal(t, private, policy)
	record, err := s.GetRecord(ctx, modality, orgID, habitat_syntax.SpacePolicyCollection, "self")
	require.NoError(t, err)
	require.NotContains(t, record.Value["policy"], "publicRead")

	require.ErrorIs(t, s.DeleteSpace(ctx, meta), spaces.ErrReservedSpace)
	require.ErrorIs(t, s.DeleteSpace(ctx, members), spaces.ErrReservedSpace)
	require.NoError(t, s.DeleteSpace(ctx, modality))
	for _, sibling := range []habitat_syntax.SpaceURI{meta, members} {
		_, err := s.GetSpacePolicy(ctx, sibling)
		require.NoError(t, err, "deleting a modality with skey=self must not delete siblings")
	}
}

func TestSpacePolicy_RoundTrip(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"pol",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	got, err := s.GetSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.Equal(t, spaces.Policy{Type: spaces.PolicyMemberSpace}, got,
		"a new space keeps the policy it was created with")

	want := spaces.Policy{
		Type:        spaces.PolicyMemberSpace,
		PublicRead:  true,
		AllowedApps: []string{"x"},
	}
	require.NoError(t, s.SetSpacePolicy(t.Context(), uri, want))
	got, err = s.GetSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.Equal(t, want, got)

	other, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"missing",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, s.DeleteSpace(t.Context(), other))
	require.ErrorIs(t, s.SetSpacePolicy(t.Context(), other, want), spaces.ErrSpaceNotFound)
	_, err = s.GetSpacePolicy(t.Context(), other)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

func TestGetRawSpacePolicy(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	uri, err := s.CreateSpace(
		t.Context(),
		orgID,
		groupType,
		"raw",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)

	raw, err := s.GetRawSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.JSONEq(t, `{"$type":"com.atproto.memberspace.policy"}`, string(raw))

	require.NoError(t, s.SetSpacePolicy(t.Context(), uri, spaces.Policy{
		Type: spaces.PolicyMemberSpace, PublicRead: true,
	}))
	raw, err = s.GetRawSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.JSONEq(t, `{"$type":"com.atproto.memberspace.policy","publicRead":true}`, string(raw))

	_, err = s.GetRawSpacePolicy(
		t.Context(),
		habitat_syntax.ConstructSpaceURI(orgID, groupType, "nope"),
	)
	require.ErrorIs(t, err, spaces.ErrSpaceNotFound)
}

func TestCreateSpaceRequiresPolicy(t *testing.T) {
	s := spaces_testutil.NewTestStore(t)
	for name, tt := range map[string]struct {
		policy  spaces.Policy
		wantErr error
	}{
		"missing":     {spaces.Policy{}, spaces.ErrInvalidPolicy},
		"unsupported": {spaces.Policy{Type: "com.example.other"}, spaces.ErrUnsupportedPolicy},
		"group":       {spaces.Policy{Type: spaces.PolicyAtgrp}, spaces.ErrUnsupportedPolicy},
	} {
		_, err := s.CreateSpace(
			t.Context(),
			orgID,
			groupType,
			habitat_syntax.SpaceKey(name),
			tt.policy,
		)
		require.ErrorIs(t, err, tt.wantErr, name)
		ok, err := s.CheckSpaceExists(
			t.Context(),
			habitat_syntax.ConstructSpaceURI(orgID, groupType, habitat_syntax.SpaceKey(name)),
		)
		require.NoError(t, err)
		require.False(t, ok, "%s: no space is created", name)
	}

	uri, err := s.CreateSpace(t.Context(), orgID, groupType, "member",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true, Unlisted: true})
	require.NoError(t, err)
	got, err := s.GetSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	require.Equal(t, spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true}, got,
		"the policy is stored in its canonical form")
}

func TestReplaceBridgeSpacePolicyRefusesOtherTypes(t *testing.T) {
	ctx := t.Context()
	db := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	member := spaces.Policy{Type: spaces.PolicyMemberSpace}
	modality, err := s.CreateSpace(ctx, orgID, "com.example.modality", "self", member)
	require.NoError(t, err)
	meta, err := s.CreateSpace(ctx, orgID, habitat_syntax.AtgrpMetaSpaceType, "self", member)
	require.NoError(t, err)

	group := spaces.Policy{
		Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: "member", Read: true}},
	}
	for _, space := range []habitat_syntax.SpaceURI{modality, meta} {
		for _, policy := range []spaces.Policy{group, {Type: spaces.PolicyPersonalSpace}} {
			require.ErrorIs(t, spaces.ReplaceBridgeSpacePolicy(ctx, s, space, policy),
				spaces.ErrUnsupportedPolicy, "%s to %s", space, policy.Type)
			stored, err := s.GetSpacePolicy(ctx, space)
			require.NoError(t, err)
			require.Equal(t, member, stored)
		}
	}
}

func TestReplaceBridgeSpacePolicyToAtgrpPublishes(t *testing.T) {
	ctx := t.Context()
	db := db_testutil.NewDB(t, spaces.Models())
	s := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	bridged, err := s.CreateSpace(ctx, orgID, "network.habitat.bridge.fake.channel", "c1",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublishMembers: true})
	require.NoError(t, err)
	published := func() (spaces.Policy, bool) {
		t.Helper()
		record, err := s.GetRecord(
			ctx, bridged, orgID, habitat_syntax.SpacePolicyCollection, "self")
		if errors.Is(err, spaces.ErrRecordNotFound) {
			return spaces.Policy{}, false
		}
		require.NoError(t, err)
		raw, err := json.Marshal(record.Value["policy"])
		require.NoError(t, err)
		policy, err := spaces.ParsePolicy(raw)
		require.NoError(t, err)
		return policy, true
	}

	// A group policy is stored unlisted, whatever it says, and published in
	// the same transaction.
	group := spaces.Policy{
		Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: "member", Read: true}},
	}
	require.NoError(t, spaces.ReplaceBridgeSpacePolicy(ctx, s, bridged, group))
	stored, err := s.GetSpacePolicy(ctx, bridged)
	require.NoError(t, err)
	want := group
	want.Unlisted = true
	require.Equal(t, want, stored)
	record, ok := published()
	require.True(t, ok)
	require.Equal(t, want, record)

	// An invalid policy changes nothing.
	tooMany := spaces.Policy{Type: spaces.PolicyAtgrp}
	for i := range 101 {
		tooMany.Grants = append(tooMany.Grants,
			spaces.AtgrpGrant{Role: fmt.Sprintf("role-%d", i), Read: true})
	}
	require.ErrorIs(t, spaces.ReplaceBridgeSpacePolicy(ctx, s, bridged, tooMany),
		spaces.ErrInvalidPolicy)
	require.ErrorIs(t, spaces.ReplaceBridgeSpacePolicy(ctx, s, bridged, spaces.Policy{}),
		spaces.ErrInvalidPolicy)
	stored, err = s.GetSpacePolicy(ctx, bridged)
	require.NoError(t, err)
	require.Equal(t, want, stored)

	// Back to another kind: the policy is saved (canonically), and the
	// published record is left to that kind's Apply hook.
	require.NoError(t, spaces.ReplaceBridgeSpacePolicy(ctx, s, bridged,
		spaces.Policy{Type: spaces.PolicyPersonalSpace, PublicRead: true}))
	stored, err = s.GetSpacePolicy(ctx, bridged)
	require.NoError(t, err)
	require.Equal(t, spaces.Policy{Type: spaces.PolicyPersonalSpace}, stored)
	_, ok = published()
	require.True(t, ok, "not this primitive's to unpublish")

	missing := habitat_syntax.ConstructSpaceURI(orgID, "network.habitat.bridge.fake.channel", "c2")
	require.ErrorIs(t, spaces.ReplaceBridgeSpacePolicy(ctx, s, missing, group),
		spaces.ErrSpaceNotFound)
}
