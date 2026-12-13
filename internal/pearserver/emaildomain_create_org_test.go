package pearserver_test

import (
	"net/http"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/emaildomain"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	pearserver_testutil "github.com/habitat-network/habitat/internal/pearserver/testutil"
)

func TestServer_CreateEmailDomainOrg(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	type result struct {
		Org   syntax.DID `json:"org"`
		Error string     `json:"error"`
	}
	post := func(
		ts *pearserver_testutil.TestServer,
		in habitat.NetworkHabitatEmaildomainCreateOrgInput,
	) (result, int) {
		var out result
		code := client.Procedure(ts.Server.CreateEmailDomainOrg, in, &out)
		return out, code
	}
	create := func(ts *pearserver_testutil.TestServer, handle, domain string) (result, int) {
		return post(ts, habitat.NetworkHabitatEmaildomainCreateOrgInput{
			Handle: handle, Domain: domain,
		})
	}
	requireAdmin := func(t *testing.T, ts *pearserver_testutil.TestServer, org, did syntax.DID) {
		t.Helper()
		groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
		membership, err := groups.GetMembership(t.Context(), org, did)
		require.NoError(t, err)
		require.Equal(t, []string{atgrp.AdminRole, atgrp.MemberRole}, membership.Roles)
		confirmed, err := groups.IsConfirmedMember(t.Context(), org, did)
		require.NoError(t, err)
		require.True(t, confirmed)
	}

	t.Run("creates org mapped to domain with no members", func(t *testing.T) {
		ts := newTestServer(t, alice)
		out, code := create(ts, "acme", "ACME.com")
		require.Equal(t, http.StatusOK, code)
		org := out.Org

		groups := atgrp.NewStore(ts.DB, ts.SpaceStore)
		isGroup, err := groups.IsGroup(t.Context(), org)
		require.NoError(t, err)
		require.True(t, isGroup)
		defaults, err := groups.DefaultRoles(t.Context(), org)
		require.NoError(t, err)
		require.Equal(t, []string{atgrp.MemberRole}, defaults)

		// Nobody is a member yet, not even the caller: the first email sign-in
		// will be admin.
		member, err := groups.IsMember(t.Context(), org, alice)
		require.NoError(t, err)
		require.False(t, member)
		about, err := groups.About(t.Context(), org)
		require.NoError(t, err)
		require.Equal(t, "acme", about.DisplayName)

		mapped, method, ok, err := ts.EmailDomainStore.LookupDomain(t.Context(), "acme.com")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, org, mapped)
		require.Equal(t, emaildomain.LoginMethodGoogle, method)
	})

	t.Run("rejects an already-mapped domain", func(t *testing.T) {
		ts := newTestServer(t, alice)
		_, code := create(ts, "acme", "acme.com")
		require.Equal(t, http.StatusOK, code)
		_, code = create(ts, "acme2", "acme.com")
		require.Equal(t, http.StatusConflict, code)
	})

	t.Run("leaves no org behind when the domain is claimed concurrently", func(t *testing.T) {
		ts := newTestServer(t, alice)
		// Another request claims the domain between this one's check and its
		// own claim.
		claimed := false
		require.NoError(t, ts.DB.Callback().Create().Before("gorm:create").Register(
			"test:claim_domain", func(tx *gorm.DB) {
				if claimed || tx.Statement.Table != "domain_mappings" {
					return
				}
				claimed = true
				// On the request's own connection, so its transaction sees it.
				err := tx.Session(&gorm.Session{NewDB: true}).Exec(
					"INSERT INTO domain_mappings (domain, org_did, login_method) VALUES (?, ?, ?)",
					"race.test", "did:web:other.example.com", emaildomain.LoginMethodGoogle,
				).Error
				require.NoError(t, err)
			},
		))
		_, code := create(ts, "racer", "race.test")
		require.Equal(t, http.StatusConflict, code)

		// The handle the failed request would have taken is still free.
		_, code = create(ts, "racer", "other.test")
		require.Equal(t, http.StatusOK, code)
	})

	t.Run("does not require auth", func(t *testing.T) {
		ts := pearserver_testutil.NewTestServer(
			t,
			pearserver_testutil.WithVerifier(
				authn.ValidatorMethodOAuth,
				&authntest.Verifier{Err: authn.ErrInvalidToken},
			),
		)
		_, code := create(ts, "acme", "acme.com")
		require.Equal(t, http.StatusOK, code)
	})

	t.Run("rejects invalid input", func(t *testing.T) {
		tests := []struct {
			name, handle, domain string
		}{
			{"empty handle", "", "acme.com"},
			{"dotted handle", "sub.acme", "acme.com"},
			{"neither domain nor creator email", "acme", ""},
			{"single-label domain", "acme", "localhost"},
			{"invalid domain", "acme", "not a domain!"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				ts := newTestServer(t, alice)
				_, code := create(ts, tt.handle, tt.domain)
				require.Equal(t, http.StatusBadRequest, code)
			})
		}
	})

	t.Run("creator email makes an invite-only org", func(t *testing.T) {
		ts := newTestServer(t, alice)
		out, code := post(ts, habitat.NetworkHabitatEmaildomainCreateOrgInput{
			Handle: "acme", CreatorEmail: " Sam@Gmail.com ",
			DisplayName: "Acme Inc", Description: "Anvils",
		})
		require.Equal(t, http.StatusOK, code)
		sam, ok, err := ts.EmailDomainStore.GetDID(t.Context(), "sam@gmail.com")
		require.NoError(t, err)
		require.True(t, ok)
		requireAdmin(t, ts, out.Org, sam)
		_, _, ok, err = ts.EmailDomainStore.LookupDomain(t.Context(), "gmail.com")
		require.NoError(t, err)
		require.False(t, ok)
		about, err := atgrp.NewStore(ts.DB, ts.SpaceStore).About(t.Context(), out.Org)
		require.NoError(t, err)
		require.Equal(t, "Acme Inc", about.DisplayName)
		require.Equal(t, "Anvils", about.Description)
	})

	t.Run("creator email with a domain", func(t *testing.T) {
		ts := newTestServer(t, alice)
		out, code := post(ts, habitat.NetworkHabitatEmaildomainCreateOrgInput{
			Handle: "acme", CreatorEmail: "alice@acme.com", Domain: "acme.com",
		})
		require.Equal(t, http.StatusOK, code)
		mapped, _, ok, err := ts.EmailDomainStore.LookupDomain(t.Context(), "acme.com")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, out.Org, mapped)
		creator, ok, err := ts.EmailDomainStore.GetDID(t.Context(), "alice@acme.com")
		require.NoError(t, err)
		require.True(t, ok)
		requireAdmin(t, ts, out.Org, creator)
		joins, ok, err := ts.EmailDomainStore.GetOrgDID(t.Context(), creator)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, out.Org, joins)
	})

	t.Run("creator who already has an identity", func(t *testing.T) {
		ts := newTestServer(t, alice)
		in := habitat.NetworkHabitatEmaildomainCreateOrgInput{
			Handle: "acme", CreatorEmail: "sam@gmail.com",
		}
		first, code := post(ts, in)
		require.Equal(t, http.StatusOK, code)
		sam, _, err := ts.EmailDomainStore.GetDID(t.Context(), "sam@gmail.com")
		require.NoError(t, err)
		in.Handle = "widgets"
		second, code := post(ts, in)
		require.Equal(t, http.StatusOK, code)
		again, _, err := ts.EmailDomainStore.GetDID(t.Context(), "sam@gmail.com")
		require.NoError(t, err)
		require.Equal(t, sam, again)
		requireAdmin(t, ts, first.Org, sam)
		requireAdmin(t, ts, second.Org, sam)
	})

	t.Run("refuses public domains", func(t *testing.T) {
		ts := newTestServer(t, alice)
		for _, creator := range []string{"", "sam@gmail.com"} {
			out, code := post(ts, habitat.NetworkHabitatEmaildomainCreateOrgInput{
				Handle: "acme", Domain: "Gmail.com", CreatorEmail: creator,
			})
			require.Equal(t, http.StatusBadRequest, code)
			require.Equal(t, "PublicDomain", out.Error)
		}
		_, code := create(ts, "acme", "acme.com")
		require.Equal(t, http.StatusOK, code)
	})

	t.Run("refuses a bad creator email", func(t *testing.T) {
		out, code := post(
			newTestServer(t, alice),
			habitat.NetworkHabitatEmaildomainCreateOrgInput{
				Handle: "acme", CreatorEmail: "not an email",
			},
		)
		require.Equal(t, http.StatusBadRequest, code)
		require.Equal(t, "InvalidEmail", out.Error)
	})

	// Otherwise anyone could be admin of an org that a company's staff join
	// just by signing in.
	t.Run("refuses a domain other than the creator's", func(t *testing.T) {
		ts := newTestServer(t, alice)
		out, code := post(ts, habitat.NetworkHabitatEmaildomainCreateOrgInput{
			Handle: "acme", CreatorEmail: "mallory@gmail.com", Domain: "acme.com",
		})
		require.Equal(t, http.StatusBadRequest, code)
		require.Equal(t, "InvalidRequest", out.Error)
		_, _, ok, err := ts.EmailDomainStore.LookupDomain(t.Context(), "acme.com")
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("a taken handle leaves nothing behind", func(t *testing.T) {
		ts := newTestServer(t, alice)
		_, code := create(ts, "acme", "acme.com")
		require.Equal(t, http.StatusOK, code)
		out, code := post(ts, habitat.NetworkHabitatEmaildomainCreateOrgInput{
			Handle: "acme", CreatorEmail: "new@gmail.com",
		})
		require.Equal(t, http.StatusConflict, code)
		require.Equal(t, "HandleTaken", out.Error)
		_, ok, err := ts.EmailDomainStore.GetDID(t.Context(), "new@gmail.com")
		require.NoError(t, err)
		require.False(t, ok)
	})
}
