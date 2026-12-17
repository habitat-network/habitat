package org_test

import (
	"net/http"
	"testing"

	orghandler "github.com/habitat-network/habitat/internal/pear/handlers/org"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/emaildomain"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
)

func TestServer_CreateEmailDomainOrg(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	create := func(
		ts *handlers_testutil.TestServer,
		handle, domain string,
	) (habitat.NetworkHabitatEmaildomainCreateOrgOutput, int) {
		var out habitat.NetworkHabitatEmaildomainCreateOrgOutput
		code := client.Procedure(
			ts.Handler(orghandler.CreateOrg),
			habitat.NetworkHabitatEmaildomainCreateOrgInput{Handle: handle, Domain: domain},
			&out,
		)
		return out, code
	}

	t.Run("creates org mapped to domain with no members", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, alice)
		out, code := create(ts, "acme", "ACME.com")
		require.Equal(t, http.StatusOK, code)
		org := syntax.DID(out.Org)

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
		ts := handlers_testutil.NewServiceAuthServer(t, alice)
		_, code := create(ts, "acme", "acme.com")
		require.Equal(t, http.StatusOK, code)
		_, code = create(ts, "acme2", "acme.com")
		require.Equal(t, http.StatusConflict, code)
	})

	t.Run("leaves no org behind when the domain is claimed concurrently", func(t *testing.T) {
		ts := handlers_testutil.NewServiceAuthServer(t, alice)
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
		ts := handlers_testutil.NewTestServer(
			t,
			handlers_testutil.WithVerifier(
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
			{"empty domain", "acme", ""},
			{"single-label domain", "acme", "localhost"},
			{"invalid domain", "acme", "not a domain!"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				ts := handlers_testutil.NewServiceAuthServer(t, alice)
				_, code := create(ts, tt.handle, tt.domain)
				require.Equal(t, http.StatusBadRequest, code)
			})
		}
	})
}
