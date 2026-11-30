package atgrp

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	inviteGroup = syntax.DID("did:plc:group")
	invitee     = syntax.DID("did:plc:alice")
	inviteKey   = syntax.RecordKey("3jzfcijpj2z2a")
)

func TestParseBoundInvite(t *testing.T) {
	construct := habitat_syntax.ConstructSpaceRecordURI
	inbox := InboxSpace(invitee)
	expected := construct(inbox, inviteGroup, InviteCollection, inviteKey)
	tests := []struct {
		name string
		uri  string
		ok   bool
	}{
		{"spec wire URI", expected.AtSpace().String(), true},
		{"storage URI", expected.String(), true},
		{
			"repo and recipient reversed",
			construct(InboxSpace(inviteGroup), invitee, InviteCollection, inviteKey).String(),
			false,
		},
		{
			"other recipient",
			construct(InboxSpace("did:plc:bob"), inviteGroup, InviteCollection, inviteKey).String(),
			false,
		},
		{
			"other group",
			construct(inbox, "did:plc:other", InviteCollection, inviteKey).String(),
			false,
		},
		{
			"wrong collection",
			construct(inbox, inviteGroup, MembershipCollection, inviteKey).String(),
			false,
		},
		{
			"wrong key",
			construct(inbox, inviteGroup, InviteCollection, "not-a-tid").String(),
			false,
		},
		{
			"wrong space type",
			construct(
				habitat_syntax.ConstructSpaceURI(invitee, MembersSpaceType, "self"),
				inviteGroup, InviteCollection, inviteKey,
			).String(),
			false,
		},
		{
			"wrong space key",
			construct(
				habitat_syntax.ConstructSpaceURI(invitee, InboxSpaceType, "other"),
				inviteGroup, InviteCollection, inviteKey,
			).String(),
			false,
		},
		{"regular AT URI", "at://did:plc:group/org.atgrp.invite/3jzfcijpj2z2a", false},
		{"garbage", "garbage", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual, err := ParseBoundInvite(tt.uri, inviteGroup, invitee)
			if tt.ok {
				require.NoError(t, err)
				require.Equal(t, expected, actual)
			} else {
				require.ErrorIs(t, err, ErrInvalidInvite)
			}
		})
	}
}

func TestValidateInviteRecord(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	valid := map[string]any{"$type": InviteCollection, "createdAt": "2026-11-27T11:00:00Z"}
	require.NoError(t, ValidateInviteRecord(valid, now))

	// An expiry must parse, follow creation and still be ahead.
	for _, malformed := range []any{7, "", "bogus", nil, "2026-11-27T11:00:00Z", "2026-11-27T12:00:00Z"} {
		valid["expiresAt"] = malformed
		require.ErrorIs(t, ValidateInviteRecord(valid, now), ErrInvalidInvite)
	}
	valid["expiresAt"] = "2026-11-27T12:00:00.000001Z"
	require.NoError(t, ValidateInviteRecord(valid, now))

	valid["$type"] = MembershipCollection
	require.ErrorIs(t, ValidateInviteRecord(valid, now), ErrInvalidInvite)
	valid["$type"] = InviteCollection
	delete(valid, "createdAt")
	require.ErrorIs(t, ValidateInviteRecord(valid, now), ErrInvalidInvite)
}
