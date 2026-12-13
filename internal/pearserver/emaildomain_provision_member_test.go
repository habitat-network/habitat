package pearserver_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/emaildomain"
	habitat_identity "github.com/habitat-network/habitat/internal/identity"
)

func TestServer_ProvisionEmailMember(t *testing.T) {
	// provision asks for email's identity as the current caller, returning
	// the DID or the error's name.
	provision := func(g *groupWrites, email string) (did syntax.DID, errName string, code int) {
		g.t.Helper()
		res := g.post(
			g.ts.Server.ProvisionEmailMember,
			habitat.NetworkHabitatEmaildomainProvisionMemberInput{Email: email},
		)
		var out struct {
			Did   syntax.DID `json:"did"`
			Error string     `json:"error"`
		}
		require.NoError(g.t, json.Unmarshal(res.Body.Bytes(), &out))
		return out.Did, out.Error, res.Code
	}
	requireNoIdentity := func(g *groupWrites, email emaildomain.Email) {
		g.t.Helper()
		_, ok, err := g.ts.EmailDomainStore.GetDID(g.t.Context(), email)
		require.NoError(g.t, err)
		require.False(g.t, ok)
	}

	t.Run("an admin's session provisions the email", func(t *testing.T) {
		g := newGroupWrites(t)
		g.asGroup(owner)
		did, _, code := provision(g, " Sam@Gmail.com ")
		require.Equal(t, http.StatusOK, code)
		sam, ok, err := g.ts.EmailDomainStore.GetDID(t.Context(), "sam@gmail.com")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, sam, did)
		policy, err := g.ts.SpaceStore.GetSpacePolicy(t.Context(), atgrp.InboxSpace(did))
		require.NoError(t, err)
		require.True(t, atgrp.IsInboxPolicy(policy))
		member, err := g.groups.IsMember(t.Context(), g.group, did)
		require.NoError(t, err)
		require.False(t, member)

		again, _, code := provision(g, "sam@gmail.com")
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, did, again)
	})

	t.Run("an email that already has an identity", func(t *testing.T) {
		g := newGroupWrites(t)
		other, err := atgrp.NewProvisioner(g.ts.DB, g.ts.SpaceStore, g.ts.Hive).CreateGroup(
			t.Context(), atgrp.CreateGroupInput{
				Handle: "bakers", About: atgrp_api.OrgAtgrpAbout{DisplayName: "Bakers"},
			},
		)
		require.NoError(t, err)
		sam, err := habitat_identity.NewEmailResolver(
			g.ts.DB, g.ts.EmailDomainStore, g.ts.Hive,
		).Provision(t.Context(), "sam@gmail.com", other)
		require.NoError(t, err)
		require.NoError(t, g.groups.Admit(t.Context(), other, sam.DID))
		before, err := g.groups.GetMembership(t.Context(), other, sam.DID)
		require.NoError(t, err)

		g.asGroup(owner)
		did, _, code := provision(g, "sam@gmail.com")
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, sam.DID, did)
		after, err := g.groups.GetMembership(t.Context(), other, sam.DID)
		require.NoError(t, err)
		require.Equal(t, before, after)
	})

	t.Run("the spec invite can be redeemed", func(t *testing.T) {
		g := newGroupWrites(t)
		g.asGroup(owner)
		did, _, code := provision(g, "sam@gmail.com")
		require.Equal(t, http.StatusOK, code)
		res := g.post(g.ts.Server.CreateRecord, map[string]any{
			"space": atgrp.InboxSpace(did).String(), "repo": g.group.String(),
			"collection": atgrp.InviteCollection,
			"record": map[string]any{
				"$type":     atgrp.InviteCollection,
				"createdAt": time.Now().UTC().Format(time.RFC3339),
			},
		})
		require.Equal(t, http.StatusOK, res.Code, "%s", res.Body)
		var invite struct {
			URI string `json:"uri"`
		}
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &invite))
		_, err := g.groups.Join(t.Context(), g.group, did, invite.URI)
		require.NoError(t, err)
		membership, err := g.groups.GetMembership(t.Context(), g.group, did)
		require.NoError(t, err)
		require.Equal(t, []string{atgrp.MemberRole}, membership.Roles)
	})

	for name, as := range map[string]func(*groupWrites){
		"refuses a member who can't invite": func(g *groupWrites) { g.asGroup(g.plain) },
		"refuses an authorizer who left the group": func(g *groupWrites) {
			g.asGroup("did:plc:stranger")
		},
		"refuses a personal session": func(g *groupWrites) { g.asAccount(owner) },
	} {
		t.Run(name, func(t *testing.T) {
			g := newGroupWrites(t)
			as(g)
			_, errName, code := provision(g, "sam@gmail.com")
			require.Equal(t, http.StatusForbidden, code)
			require.Equal(t, "NotAuthorized", errName)
			requireNoIdentity(g, "sam@gmail.com")
		})
	}

	t.Run("refuses a bad email", func(t *testing.T) {
		g := newGroupWrites(t)
		g.asGroup(owner)
		_, errName, code := provision(g, "not an email")
		require.Equal(t, http.StatusBadRequest, code)
		require.Equal(t, "InvalidEmail", errName)
	})
}
