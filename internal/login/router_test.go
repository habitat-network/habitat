package login_test

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

// stubProvider is a login.Provider whose results and errors a test controls.
type stubProvider struct {
	loginID      string
	authorizeErr error
	exchangeErr  error
	loginHint    string
	exchanges    int
}

func (p *stubProvider) Authorize(
	_ context.Context,
	loginHint string,
) (string, string, string, error) {
	p.loginHint = loginHint
	if p.authorizeErr != nil {
		return "", "", "", p.authorizeErr
	}
	return "https://provider.example.com/authorize", "state", "provider-state", nil
}

func (p *stubProvider) Exchange(
	_ context.Context,
	_ url.Values,
	_ string,
) (string, login.Profile, error) {
	p.exchanges++
	if p.exchangeErr != nil {
		return "", login.Profile{}, p.exchangeErr
	}
	return p.loginID, login.Profile{}, nil
}

// newEmailOrg creates an email-domain org as network.habitat.emaildomain.
// createOrg does: an org.atgrp group with no members, mapped to acme.com.
func newEmailOrg(t *testing.T) (*emaildomain.Store, *atgrp.Store, syntax.DID) {
	t.Helper()
	db := db_testutil.NewDB(t, spaces.Models(), hive.Models(), emaildomain.Models())
	spaceStore := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	hve, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	orgDID, err := atgrp.NewProvisioner(db, spaceStore, hve).CreateGroup(
		t.Context(), atgrp.CreateGroupInput{
			Handle: "acme",
			About:  atgrp_api.OrgAtgrpAbout{DisplayName: "Acme"},
		},
	)
	require.NoError(t, err)
	emailStore, err := emaildomain.NewStore(db)
	require.NoError(t, err)
	require.NoError(t, emailStore.CreateDomainMapping(
		t.Context(), "acme.com", orgDID, emaildomain.LoginMethodGoogle,
	))
	return emailStore, atgrp.NewStore(db, spaceStore), orgDID
}

func TestLoginRouterEmailDomain(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	alice := syntax.DID("did:web:alice.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "alice@acme.com", orgDID, alice))
	requireNotMember := func(t *testing.T, member syntax.DID) {
		t.Helper()
		ok, err := groups.IsMember(t.Context(), orgDID, member)
		require.NoError(t, err)
		require.False(t, ok)
	}

	google := &stubProvider{loginID: "alice@acme.com"}
	router := &login.Router{
		Pds:        &stubProvider{},
		Google:     google,
		EmailStore: emailStore,
		Groups:     groups,
	}

	t.Run("authorizes without revealing an email nobody typed", func(t *testing.T) {
		redirect, state, key, err := router.Authorize(t.Context(), login.Account{DID: alice})
		require.NoError(t, err)
		require.NotEmpty(t, redirect)
		require.Equal(t, "state", state)
		require.Equal(t, "provider-state", key)
		require.Empty(t, google.loginHint)

		_, _, _, err = router.Authorize(
			t.Context(), login.Account{DID: alice, Email: "alice@acme.com"},
		)
		require.NoError(t, err)
		require.Equal(t, "alice@acme.com", google.loginHint)

		// Authorizing alone must not enroll the DID.
		requireNotMember(t, alice)
	})

	t.Run("exchange admits the first member as admin", func(t *testing.T) {
		_, err := router.Exchange(
			t.Context(),
			login.Account{DID: alice},
			url.Values{},
			"provider-state",
		)
		require.NoError(t, err)
		membership, err := groups.GetMembership(t.Context(), orgDID, alice)
		require.NoError(t, err)
		require.Equal(t, []string{atgrp.AdminRole, atgrp.MemberRole}, membership.Roles)
	})

	t.Run("email match is case-insensitive", func(t *testing.T) {
		google.loginID = "Alice@Acme.com"
		_, err := router.Exchange(
			t.Context(),
			login.Account{DID: alice},
			url.Values{},
			"provider-state",
		)
		require.NoError(t, err)
		require.Equal(t, 2, google.exchanges)
	})

	t.Run("mismatched email is rejected and grants no membership", func(t *testing.T) {
		bob := syntax.DID("did:web:bob.example.com")
		require.NoError(t, emailStore.Provision(t.Context(), "bob@acme.com", orgDID, bob))

		mallory := &stubProvider{loginID: "mallory@acme.com"}
		mismatchRouter := &login.Router{
			Google: mallory, EmailStore: emailStore, Groups: groups,
		}
		_, err := mismatchRouter.Exchange(t.Context(), login.Account{DID: bob}, url.Values{}, "")
		require.ErrorContains(t, err, "login id mismatch")
		requireNotMember(t, bob)
	})

	t.Run("provider exchange error is wrapped", func(t *testing.T) {
		carol := syntax.DID("did:web:carol.example.com")
		require.NoError(t, emailStore.Provision(t.Context(), "carol@acme.com", orgDID, carol))

		failing := &stubProvider{exchangeErr: errors.New("boom")}
		failingRouter := &login.Router{
			Google: failing, EmailStore: emailStore, Groups: groups,
		}
		_, err := failingRouter.Exchange(t.Context(), login.Account{DID: carol}, url.Values{}, "")
		require.ErrorContains(t, err, "failed to exchange code")
	})

	t.Run("unsupported login method is rejected", func(t *testing.T) {
		otherOrgDID := syntax.DID("did:web:legacy.example.com")
		require.NoError(t, emailStore.CreateDomainMapping(
			t.Context(), "legacy.example.com", otherOrgDID, emaildomain.LoginMethod("password"),
		))
		dave := syntax.DID("did:web:dave.example.com")
		require.NoError(
			t, emailStore.Provision(t.Context(), "dave@legacy.example.com", otherOrgDID, dave),
		)

		router := &login.Router{Google: google, EmailStore: emailStore}
		_, _, _, err := router.Authorize(t.Context(), login.Account{DID: dave})
		require.ErrorContains(t, err, "unsupported login provider")
		_, err = router.Exchange(t.Context(), login.Account{DID: dave}, url.Values{}, "")
		require.ErrorContains(t, err, "unsupported login provider")
	})

	t.Run("google not configured is rejected", func(t *testing.T) {
		router := &login.Router{EmailStore: emailStore}
		_, _, _, err := router.Authorize(t.Context(), login.Account{DID: alice})
		require.ErrorContains(t, err, "unsupported login provider")
		_, err = router.Exchange(t.Context(), login.Account{DID: alice}, url.Values{}, "")
		require.ErrorContains(t, err, "unsupported login provider")
	})
}

func TestLoginRouterEmailDomainWithoutGroups(t *testing.T) {
	emailStore, _, orgDID := newEmailOrg(t)
	alice := syntax.DID("did:web:alice.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "alice@acme.com", orgDID, alice))

	google := &stubProvider{loginID: "alice@acme.com"}
	router := &login.Router{Google: google, EmailStore: emailStore}

	_, _, _, err := router.Authorize(t.Context(), login.Account{DID: alice})
	require.NoError(t, err)
	// Without a group store the member is not enrolled, but sign-in still
	// succeeds.
	_, err = router.Exchange(t.Context(), login.Account{DID: alice}, url.Values{}, "")
	require.NoError(t, err)
}

func TestLoginRouterEmailStoreError(t *testing.T) {
	// A database without the email tables makes GetLoginMethod fail.
	brokenStore, err := emaildomain.NewStore(db_testutil.NewDB(t))
	require.NoError(t, err)

	router := &login.Router{
		Pds:        &stubProvider{},
		Google:     &stubProvider{},
		EmailStore: brokenStore,
	}
	_, _, _, err = router.Authorize(
		t.Context(),
		login.Account{DID: syntax.DID("did:web:alice.example.com")},
	)
	require.ErrorContains(t, err, "get email login method")
	_, err = router.Exchange(
		t.Context(),
		login.Account{DID: syntax.DID("did:web:alice.example.com")},
		url.Values{},
		"",
	)
	require.ErrorContains(t, err, "get email login method")
}

func TestLoginRouterPDSFallback(t *testing.T) {
	emailStore, _, _ := newEmailOrg(t)
	unknown := syntax.DID("did:web:unknown.example.com")

	t.Run("authorize and exchange fall back to the PDS", func(t *testing.T) {
		pds := &stubProvider{loginID: unknown.String()}
		router := &login.Router{Pds: pds, Google: &stubProvider{}, EmailStore: emailStore}

		_, _, key, err := router.Authorize(t.Context(), login.Account{DID: unknown})
		require.NoError(t, err)
		// The PDS is asked to sign in as the DID the login hint resolved to.
		require.Equal(t, unknown.String(), pds.loginHint)

		_, err = router.Exchange(t.Context(), login.Account{DID: unknown}, url.Values{}, key)
		require.NoError(t, err)
		require.Equal(t, 1, pds.exchanges)
	})

	t.Run("without an email store", func(t *testing.T) {
		pds := &stubProvider{loginID: unknown.String()}
		router := &login.Router{Pds: pds}

		_, _, key, err := router.Authorize(t.Context(), login.Account{DID: unknown})
		require.NoError(t, err)
		require.Equal(t, unknown.String(), pds.loginHint)
		_, err = router.Exchange(t.Context(), login.Account{DID: unknown}, url.Values{}, key)
		require.NoError(t, err)
	})

	t.Run("pds exchange failure is wrapped", func(t *testing.T) {
		pds := &stubProvider{exchangeErr: errors.New("boom")}
		router := &login.Router{Pds: pds}
		_, err := router.Exchange(t.Context(), login.Account{DID: unknown}, url.Values{}, "")
		require.ErrorContains(t, err, "failed to exchange code")
	})
}

// TestLoginRouterEmailDomainLaterMembers admits members after the first with
// the group's default roles, and keeps the roles of a member signing in again.
func TestLoginRouterEmailDomainLaterMembers(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	alice := syntax.DID("did:web:alice.example.com")
	bob := syntax.DID("did:web:bob.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "alice@acme.com", orgDID, alice))
	require.NoError(t, emailStore.Provision(t.Context(), "bob@acme.com", orgDID, bob))

	google := &stubProvider{}
	router := &login.Router{Google: google, EmailStore: emailStore, Groups: groups}
	signIn := func(t *testing.T, member syntax.DID, email string) {
		t.Helper()
		google.loginID = email
		_, err := router.Exchange(t.Context(), login.Account{DID: member}, url.Values{}, "")
		require.NoError(t, err)
	}
	requireAdmitted := func(t *testing.T, member syntax.DID, roles []string) {
		t.Helper()
		membership, err := groups.GetMembership(t.Context(), orgDID, member)
		require.NoError(t, err)
		require.Equal(t, roles, membership.Roles)
		confirmed, err := groups.IsConfirmedMember(t.Context(), orgDID, member)
		require.NoError(t, err)
		require.True(t, confirmed)
	}

	signIn(t, alice, "alice@acme.com")
	requireAdmitted(t, alice, []string{atgrp.AdminRole, atgrp.MemberRole})
	signIn(t, bob, "bob@acme.com")
	requireAdmitted(t, bob, []string{atgrp.MemberRole})

	// Signing in again keeps the roles the member holds.
	signIn(t, alice, "alice@acme.com")
	requireAdmitted(t, alice, []string{atgrp.AdminRole, atgrp.MemberRole})
}

// TestLoginRouterEmailWithoutOrg signs in an email whose domain isn't mapped:
// it goes to Google like any other, and joins nothing by signing in.
func TestLoginRouterEmailWithoutOrg(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	sam := syntax.DID("did:web:sam.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "sam@gmail.com", "", sam))
	google := &stubProvider{loginID: "sam@gmail.com"}
	router := &login.Router{
		Pds: &stubProvider{}, Google: google, EmailStore: emailStore, Groups: groups,
	}
	_, _, _, err := router.Authorize(t.Context(), login.Account{DID: sam})
	require.NoError(t, err)
	require.Empty(t, google.loginHint)
	_, err = router.Exchange(t.Context(), login.Account{DID: sam}, url.Values{}, "")
	require.NoError(t, err)
	member, err := groups.IsMember(t.Context(), orgDID, sam)
	require.NoError(t, err)
	require.False(t, member)

	google.loginID = "mallory@gmail.com"
	_, err = router.Exchange(t.Context(), login.Account{DID: sam}, url.Values{}, "")
	require.ErrorIs(t, err, login.ErrWrongAccount)
	// Whoever started this by handle doesn't learn the email behind it.
	require.NotContains(t, err.Error(), "sam@gmail.com")
	_, err = router.Exchange(
		t.Context(), login.Account{DID: sam, Email: "sam@gmail.com"}, url.Values{}, "",
	)
	require.ErrorContains(t, err, "sign in with sam@gmail.com")
}

// TestLoginRouterRemovedInviteeStaysRemoved signs in someone who was invited
// by email and then removed: signing in doesn't bring them back.
func TestLoginRouterRemovedInviteeStaysRemoved(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	owner := syntax.DID("did:web:owner.example.com")
	sam := syntax.DID("did:web:sam.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "sam@gmail.com", "", sam))
	require.NoError(t, groups.Admit(t.Context(), orgDID, owner))
	require.NoError(t, groups.Admit(t.Context(), orgDID, sam))
	require.NoError(t, groups.DeleteMembership(t.Context(), orgDID, sam))
	router := &login.Router{
		Google: &stubProvider{loginID: "sam@gmail.com"}, EmailStore: emailStore, Groups: groups,
	}
	_, err := router.Exchange(t.Context(), login.Account{DID: sam}, url.Values{}, "")
	require.NoError(t, err)
	member, err := groups.IsMember(t.Context(), orgDID, sam)
	require.NoError(t, err)
	require.False(t, member)
}

func TestLoginRouterPDSWrongAccount(t *testing.T) {
	router := &login.Router{Pds: &stubProvider{loginID: "did:plc:mallory"}}
	_, err := router.Exchange(t.Context(), login.Account{DID: "did:plc:alice"}, url.Values{}, "")
	require.ErrorIs(t, err, login.ErrWrongAccount)
}

// fakeProvisioner gives every email the same DID, counting how often.
type fakeProvisioner struct {
	did   syntax.DID
	calls int
}

func (f *fakeProvisioner) ProvisionSignedIn(
	context.Context, emaildomain.Email,
) (*identity.Identity, error) {
	f.calls++
	return &identity.Identity{DID: f.did}, nil
}

// TestLoginRouterNewEmail signs in someone at a mapped domain who has no
// identity yet: they get one, and join the org, only once Google says the
// email is theirs.
func TestLoginRouterNewEmail(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	alice := syntax.DID("did:web:alice.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "alice@acme.com", orgDID, alice))
	google := &stubProvider{loginID: "mallory@gmail.com"}
	emails := &fakeProvisioner{did: alice}
	router := &login.Router{
		Pds:        &stubProvider{},
		Google:     google,
		EmailStore: emailStore,
		Groups:     groups,
		Emails:     emails,
	}
	account := login.Account{Email: "alice@acme.com"}

	_, _, _, err := router.Authorize(t.Context(), account)
	require.NoError(t, err)
	require.Equal(t, "alice@acme.com", google.loginHint)
	_, err = router.Exchange(t.Context(), account, url.Values{}, "")
	require.ErrorIs(t, err, login.ErrWrongAccount)
	require.Zero(t, emails.calls)

	google.loginID = "alice@acme.com"
	did, err := router.Exchange(t.Context(), account, url.Values{}, "")
	require.NoError(t, err)
	require.Equal(t, alice, did)
	member, err := groups.IsMember(t.Context(), orgDID, alice)
	require.NoError(t, err)
	require.True(t, member)

	// Nobody at an unmapped domain gets this far without an identity.
	_, _, _, err = router.Authorize(t.Context(), login.Account{Email: "sam@gmail.com"})
	require.ErrorIs(t, err, identity.ErrDIDNotFound)
}
