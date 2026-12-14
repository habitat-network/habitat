package login_test

import (
	"context"
	"errors"
	"net/url"
	"testing"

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

	t.Run("authorizes with the provisioned email as login hint", func(t *testing.T) {
		redirect, state, key, err := router.Authorize(t.Context(), alice)
		require.NoError(t, err)
		require.NotEmpty(t, redirect)
		require.Equal(t, "state", state)
		require.Equal(t, "provider-state", key)
		require.Equal(t, "alice@acme.com", google.loginHint)

		// Authorizing alone must not enroll the DID.
		requireNotMember(t, alice)
	})

	t.Run("exchange admits the first member as admin", func(t *testing.T) {
		require.NoError(t, router.Exchange(t.Context(), alice, url.Values{}, "provider-state"))
		membership, err := groups.GetMembership(t.Context(), orgDID, alice)
		require.NoError(t, err)
		require.Equal(t, []string{atgrp.AdminRole, atgrp.MemberRole}, membership.Roles)
	})

	t.Run("email match is case-insensitive", func(t *testing.T) {
		google.loginID = "Alice@Acme.com"
		require.NoError(t, router.Exchange(t.Context(), alice, url.Values{}, "provider-state"))
		require.Equal(t, 2, google.exchanges)
	})

	t.Run("mismatched email is rejected and grants no membership", func(t *testing.T) {
		bob := syntax.DID("did:web:bob.example.com")
		require.NoError(t, emailStore.Provision(t.Context(), "bob@acme.com", orgDID, bob))

		mallory := &stubProvider{loginID: "mallory@acme.com"}
		mismatchRouter := &login.Router{
			Google: mallory, EmailStore: emailStore, Groups: groups,
		}
		err := mismatchRouter.Exchange(t.Context(), bob, url.Values{}, "")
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
		err := failingRouter.Exchange(t.Context(), carol, url.Values{}, "")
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
		_, _, _, err := router.Authorize(t.Context(), dave)
		require.ErrorContains(t, err, "unsupported login provider")
		err = router.Exchange(t.Context(), dave, url.Values{}, "")
		require.ErrorContains(t, err, "unsupported login provider")
	})

	t.Run("google not configured is rejected", func(t *testing.T) {
		router := &login.Router{EmailStore: emailStore}
		_, _, _, err := router.Authorize(t.Context(), alice)
		require.ErrorContains(t, err, "unsupported login provider")
		err = router.Exchange(t.Context(), alice, url.Values{}, "")
		require.ErrorContains(t, err, "unsupported login provider")
	})
}

func TestLoginRouterEmailDomainWithoutGroups(t *testing.T) {
	emailStore, _, orgDID := newEmailOrg(t)
	alice := syntax.DID("did:web:alice.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "alice@acme.com", orgDID, alice))

	google := &stubProvider{loginID: "alice@acme.com"}
	router := &login.Router{Google: google, EmailStore: emailStore}

	_, _, _, err := router.Authorize(t.Context(), alice)
	require.NoError(t, err)
	// Without a group store the member is not enrolled, but sign-in still
	// succeeds.
	require.NoError(t, router.Exchange(t.Context(), alice, url.Values{}, ""))
}

// A personal email's identity belongs to no org: it signs in with Google and
// is admitted nowhere.
func TestLoginRouterPersonalEmail(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	alice := syntax.DID("did:web:alice.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "alice@gmail.com", "", alice))

	google := &stubProvider{loginID: "alice@gmail.com"}
	router := &login.Router{
		Pds: &stubProvider{}, Google: google, EmailStore: emailStore, Groups: groups,
	}

	_, _, _, err := router.Authorize(t.Context(), alice)
	require.NoError(t, err)
	require.Equal(t, "alice@gmail.com", google.loginHint)
	require.NoError(t, router.Exchange(t.Context(), alice, url.Values{}, ""))
	require.Equal(t, 1, google.exchanges)

	member, err := groups.IsMember(t.Context(), orgDID, alice)
	require.NoError(t, err)
	require.False(t, member)

	// Only the owner of the email may sign in as it.
	google.loginID = "mallory@gmail.com"
	require.ErrorContains(
		t, router.Exchange(t.Context(), alice, url.Values{}, ""), "login id mismatch",
	)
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
	_, _, _, err = router.Authorize(t.Context(), syntax.DID("did:web:alice.example.com"))
	require.ErrorContains(t, err, "get email login method")
	err = router.Exchange(t.Context(), syntax.DID("did:web:alice.example.com"), url.Values{}, "")
	require.ErrorContains(t, err, "get email login method")
}

func TestLoginRouterPDSFallback(t *testing.T) {
	emailStore, _, _ := newEmailOrg(t)
	unknown := syntax.DID("did:web:unknown.example.com")

	t.Run("authorize and exchange fall back to the PDS", func(t *testing.T) {
		pds := &stubProvider{loginID: unknown.String()}
		router := &login.Router{Pds: pds, Google: &stubProvider{}, EmailStore: emailStore}

		_, _, key, err := router.Authorize(t.Context(), unknown)
		require.NoError(t, err)
		// The PDS is asked to sign in as the DID the login hint resolved to.
		require.Equal(t, unknown.String(), pds.loginHint)

		require.NoError(t, router.Exchange(t.Context(), unknown, url.Values{}, key))
		require.Equal(t, 1, pds.exchanges)
	})

	t.Run("without an email store", func(t *testing.T) {
		pds := &stubProvider{loginID: unknown.String()}
		router := &login.Router{Pds: pds}

		_, _, key, err := router.Authorize(t.Context(), unknown)
		require.NoError(t, err)
		require.Equal(t, unknown.String(), pds.loginHint)
		require.NoError(t, router.Exchange(t.Context(), unknown, url.Values{}, key))
	})

	t.Run("the PDS signing in someone else is refused", func(t *testing.T) {
		pds := &stubProvider{loginID: "did:web:mallory.example.com"}
		router := &login.Router{Pds: pds}
		err := router.Exchange(t.Context(), unknown, url.Values{}, "")
		require.ErrorIs(t, err, login.ErrWrongAccount)
	})

	t.Run("pds exchange failure is wrapped", func(t *testing.T) {
		pds := &stubProvider{exchangeErr: errors.New("boom")}
		router := &login.Router{Pds: pds}
		err := router.Exchange(t.Context(), unknown, url.Values{}, "")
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
		require.NoError(t, router.Exchange(t.Context(), member, url.Values{}, ""))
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

// linkCall is one call of a recordingLinks.
type linkCall struct {
	group, member syntax.DID
	email         emaildomain.Email
	issuer        string
}

// recordingLinks is a login.LinkWriter that records its calls and fails with
// err when set.
type recordingLinks struct {
	calls []linkCall
	err   error
}

func (l *recordingLinks) AttestOIDC(
	_ context.Context, group, member syntax.DID, email emaildomain.Email, issuer string,
) error {
	l.calls = append(l.calls, linkCall{group, member, email, issuer})
	return l.err
}

func TestGoogleSignInWritesOIDCLink(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	alice := syntax.DID("did:web:alice.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "alice@acme.com", orgDID, alice))
	links := &recordingLinks{}
	router := &login.Router{
		Google: &stubProvider{loginID: "Alice@Acme.com"}, EmailStore: emailStore,
		Groups: groups, Links: links,
	}

	require.NoError(t, router.Exchange(t.Context(), alice, url.Values{}, ""))
	require.Equal(t, []linkCall{{
		group: orgDID, member: alice, email: "alice@acme.com",
		issuer: login.GoogleIssuer,
	}}, links.calls)
	member, err := groups.IsMember(t.Context(), orgDID, alice)
	require.NoError(t, err)
	require.True(t, member)

	// Without a group store the member is not admitted, but the link is
	// still the org's.
	links.calls = nil
	router.Groups = nil
	require.NoError(t, router.Exchange(t.Context(), alice, url.Values{}, ""))
	require.Len(t, links.calls, 1)
}

func TestPDSSignInWritesNoLink(t *testing.T) {
	emailStore, groups, _ := newEmailOrg(t)
	links := &recordingLinks{}
	pdsUser := syntax.DID("did:web:pds.example.com")
	personal := syntax.DID("did:web:solo.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "solo@gmail.com", "", personal))
	router := &login.Router{
		Pds:    &stubProvider{loginID: pdsUser.String()},
		Google: &stubProvider{loginID: "solo@gmail.com"}, EmailStore: emailStore,
		Groups: groups, Links: links,
	}

	require.NoError(t, router.Exchange(t.Context(), pdsUser, url.Values{}, ""))
	// A personal email belongs to no org, so no org holds its link.
	require.NoError(t, router.Exchange(t.Context(), personal, url.Values{}, ""))
	require.Empty(t, links.calls)
}

func TestPassthroughSignInWritesNoLink(t *testing.T) {
	emailStore, groups, _ := newEmailOrg(t)
	links := &recordingLinks{}
	router := &login.Router{
		Passthrough: &stubProvider{}, EmailStore: emailStore, Groups: groups, Links: links,
	}
	did := syntax.DID("did:web:dev" + login.PassthroughHandleSuffix)
	require.NoError(t, router.Exchange(t.Context(), did, url.Values{}, ""))
	require.Empty(t, links.calls)
}

func TestOIDCLinkFailureFailsSignIn(t *testing.T) {
	emailStore, groups, orgDID := newEmailOrg(t)
	alice := syntax.DID("did:web:alice.example.com")
	require.NoError(t, emailStore.Provision(t.Context(), "alice@acme.com", orgDID, alice))
	links := &recordingLinks{err: errors.New("boom")}
	router := &login.Router{
		Google: &stubProvider{loginID: "alice@acme.com"}, EmailStore: emailStore,
		Groups: groups, Links: links,
	}
	err := router.Exchange(t.Context(), alice, url.Values{}, "")
	require.ErrorContains(t, err, "boom")
	require.Len(t, links.calls, 1)

	// A sign-in with the wrong account writes no link.
	links.calls = nil
	router.Google = &stubProvider{loginID: "mallory@acme.com"}
	require.ErrorIs(t, router.Exchange(t.Context(), alice, url.Values{}, ""),
		login.ErrWrongAccount)
	require.Empty(t, links.calls)
}
