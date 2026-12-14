package identity

import (
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/hive"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
)

type emailFixture struct {
	resolver   *EmailResolver
	emailStore *emaildomain.Store
	groups     *atgrp.Store
	spaces     *spaces.Store
	hive       hive.Hive
	org        syntax.DID
}

// newEmailFixture wires an EmailResolver over one shared DB, with a
// creator-less "acme" org mapped to acme.com.
func newEmailFixture(t *testing.T) emailFixture {
	t.Helper()
	db := pear_testutil.NewPearDB(t)
	h, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	spacesStore := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	emailStore, err := emaildomain.NewStore(db)
	require.NoError(t, err)
	org, err := atgrp.NewProvisioner(db, spacesStore, h).CreateGroup(
		t.Context(), atgrp.CreateGroupInput{
			Handle: "acme", About: atgrp_api.OrgAtgrpAbout{DisplayName: "acme"},
		},
	)
	require.NoError(t, err)
	require.NoError(t, emailStore.CreateDomainMapping(
		t.Context(), "acme.com", org, emaildomain.LoginMethodGoogle,
	))
	return emailFixture{
		resolver:   NewEmailResolver(db, emailStore, h),
		emailStore: emailStore,
		groups:     atgrp.NewStore(db, spacesStore),
		spaces:     spacesStore,
		hive:       h,
		org:        org,
	}
}

func (f emailFixture) memberships(t *testing.T) int {
	t.Helper()
	collection := syntax.NSID(atgrp.MembershipCollection)
	records, err := f.spaces.ListRecords(
		t.Context(), atgrp.MembersSpace(f.org), f.org, &collection,
	)
	require.NoError(t, err)
	return len(records)
}

// Minting an identity must not, by itself, enroll it in the org: org
// membership is only granted once the user actually completes sign-in with
// that email (see login.Router.Exchange), so a mistyped or unowned email
// never becomes a ghost member.
func TestEmailResolverMintsWithoutOrgMembership(t *testing.T) {
	f := newEmailFixture(t)
	ident, err := f.resolver.ProvisionSignedIn(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.Equal(t, syntax.Handle("alice.acme.example.com"), ident.Handle)

	member, err := f.groups.IsMember(t.Context(), f.org, ident.DID)
	require.NoError(t, err)
	require.False(t, member)
	require.Equal(t, 0, f.memberships(t))

	did, ok, err := f.emailStore.GetDID(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, ident.DID, did)

	served, err := f.hive.LookupDID(t.Context(), ident.DID)
	require.NoError(t, err)
	require.Equal(t, ident.DID, served.DID)
}

func TestEmailResolverDistinctEmailsGetDistinctIdentities(t *testing.T) {
	f := newEmailFixture(t)
	alice, err := f.resolver.ProvisionSignedIn(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	bob, err := f.resolver.ProvisionSignedIn(t.Context(), "bob@acme.com")
	require.NoError(t, err)
	require.NotEqual(t, alice.DID, bob.DID)
	require.Equal(t, 0, f.memberships(t))
}

func TestEmailResolverReturningMember(t *testing.T) {
	f := newEmailFixture(t)
	first, err := f.resolver.ProvisionSignedIn(t.Context(), "alice@acme.com")
	require.NoError(t, err)

	// Differently-cased input normalizes to the same email.
	email, err := emaildomain.ParseEmail("Alice@ACME.com")
	require.NoError(t, err)
	again, err := f.resolver.ProvisionSignedIn(t.Context(), email)
	require.NoError(t, err)
	require.Equal(t, first.DID, again.DID)
	require.Equal(t, 0, f.memberships(t))
}

// Anyone can look an email up, so doing so mints nothing, even at a mapped
// domain: that waits until someone proves the email is theirs.
func TestEmailResolverLookupDoesNotMint(t *testing.T) {
	f := newEmailFixture(t)
	_, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@acme.com")
	require.ErrorIs(t, err, emaildomain.ErrNotProvisioned)
	_, ok, err := f.emailStore.GetDID(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.False(t, ok)

	alice, err := f.resolver.ProvisionSignedIn(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	found, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.Equal(t, alice.DID, found.DID)
}

func TestEmailResolverUnknownDomain(t *testing.T) {
	f := newEmailFixture(t)
	_, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@other.com")
	require.ErrorIs(t, err, identity.ErrDIDNotFound)
	require.NotErrorIs(t, err, emaildomain.ErrNotProvisioned)
	_, err = f.resolver.ProvisionSignedIn(t.Context(), "alice@other.com")
	require.ErrorIs(t, err, identity.ErrDIDNotFound)
	_, ok, err := f.emailStore.GetDID(t.Context(), "alice@other.com")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestEmailResolverHandleCollision(t *testing.T) {
	f := newEmailFixture(t)
	alice, err := f.resolver.ProvisionSignedIn(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	// "a.lice" sanitizes to the same "alice" handle prefix.
	other, err := f.resolver.ProvisionSignedIn(t.Context(), "a.lice@acme.com")
	require.NoError(t, err)
	require.NotEqual(t, alice.DID, other.DID)
	require.Regexp(t, `^alice[0-9a-f]{8}\.acme\.example\.com$`, other.Handle.String())
}

func TestEmailResolverConcurrentSameEmail(t *testing.T) {
	f := newEmailFixture(t)
	var (
		wg      sync.WaitGroup
		results [2]*identity.Identity
		errs    [2]error
	)
	for i := range 2 {
		wg.Go(func() {
			results[i], errs[i] = f.resolver.ProvisionSignedIn(t.Context(), "alice@acme.com")
		})
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.Equal(t, results[0].DID, results[1].DID)
	// The losing attempt rolled back its email->DID mapping write, leaving a
	// single mapping and no org membership (minting never grants one).
	did, ok, err := f.emailStore.GetDID(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, results[0].DID, did)
	require.Equal(t, 0, f.memberships(t))
}

// An invited email, or a new org's creator, gets an identity named under that
// org without its domain being mapped, and without joining anything.
func TestProvisionUnmappedEmail(t *testing.T) {
	f := newEmailFixture(t)
	sam, err := f.resolver.Provision(t.Context(), "sam@gmail.com", f.org)
	require.NoError(t, err)
	require.Equal(t, syntax.Handle("sam.acme.example.com"), sam.Handle)
	_, ok, err := f.emailStore.GetOrgDID(t.Context(), sam.DID)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, 0, f.memberships(t))

	again, err := f.resolver.Provision(t.Context(), "sam@gmail.com", f.org)
	require.NoError(t, err)
	require.Equal(t, sam.DID, again.DID)
	// Once provisioned, a plain lookup finds it, which is how they sign in.
	found, err := f.resolver.ResolveEmailIdentity(t.Context(), "sam@gmail.com")
	require.NoError(t, err)
	require.Equal(t, sam.DID, found.DID)
}

func TestProvisionMappedEmailKeepsItsDomainOrg(t *testing.T) {
	f := newEmailFixture(t)
	alice, err := f.resolver.Provision(
		t.Context(), "alice@acme.com", "did:web:other.example.com",
	)
	require.NoError(t, err)
	org, ok, err := f.emailStore.GetOrgDID(t.Context(), alice.DID)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, f.org, org)
}

func TestProvisionConcurrentSameEmail(t *testing.T) {
	f := newEmailFixture(t)
	var (
		wg      sync.WaitGroup
		results [2]*identity.Identity
		errs    [2]error
	)
	for i := range 2 {
		wg.Go(func() {
			results[i], errs[i] = f.resolver.Provision(t.Context(), "sam@gmail.com", f.org)
		})
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.Equal(t, results[0].DID, results[1].DID)
}

func emailServer(f emailFixture, opts ...func(*Server)) *Server {
	s := &Server{
		hive: f.hive,
		directory: NewEmailDirectory(
			NewWrappedDirectory(f.hive, identity.NewMockDirectory()),
			WithEmailResolver(f.resolver),
		),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func TestResolveIdentityEmail(t *testing.T) {
	f := newEmailFixture(t)
	var failure struct{ Error string }
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		emailServer(f).ResolveIdentity,
		url.Values{"identifier": []string{"alice@acme.com"}},
		&failure,
	)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "EmailNotProvisioned", failure.Error)

	_, err := f.resolver.ProvisionSignedIn(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	var out atproto.IdentityDefs_IdentityInfo
	code = httpx_testutil.NewTestXRPCClient(t).Query(
		emailServer(f).ResolveIdentity,
		url.Values{"identifier": []string{"alice@acme.com"}},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "alice.acme.example.com", out.Handle)
	// Resolving the identity alone must not enroll it in the org.
	member, err := f.groups.IsMember(t.Context(), f.org, syntax.DID(out.Did))
	require.NoError(t, err)
	require.False(t, member)
}

func TestResolveHandleEmail(t *testing.T) {
	f := newEmailFixture(t)
	_, err := f.resolver.ProvisionSignedIn(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	var out atproto.IdentityResolveHandle_Output
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		emailServer(f).ResolveHandle,
		url.Values{"handle": []string{"alice@acme.com"}},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	did, ok, err := f.emailStore.GetDID(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, did.String(), out.Did)
}

func TestResolveIdentityEmailUnknownDomain(t *testing.T) {
	f := newEmailFixture(t)
	var out struct{}
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		emailServer(f).ResolveIdentity,
		url.Values{"identifier": []string{"alice@other.com"}},
		&out,
	)
	require.Equal(t, http.StatusBadRequest, code)
}

func TestResolveIdentityEmailDisabled(t *testing.T) {
	f := newEmailFixture(t)
	s := emailServer(f, func(s *Server) { s.directory.emailResolver = nil })
	var out struct{}
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		s.ResolveIdentity,
		url.Values{"identifier": []string{"alice@acme.com"}},
		&out,
	)
	require.Equal(t, http.StatusBadRequest, code)
	_, ok, err := f.emailStore.GetDID(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.False(t, ok)
}
