package identity

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/hive"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// fakeInboxes records the spaces an EmailResolver creates.
type fakeInboxes struct {
	mu      sync.Mutex
	created []habitat_syntax.SpaceURI
	policy  spaces.Policy
	err     error
}

func (f *fakeInboxes) Create(
	_ context.Context,
	authority syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	uri := habitat_syntax.ConstructSpaceURI(authority, spaceType, skey)
	f.created = append(f.created, uri)
	f.policy = policy
	return uri, nil
}

// spaceCreatorFunc adapts a function to SpaceCreator.
type spaceCreatorFunc func(did syntax.DID, typ syntax.NSID, policy spaces.Policy) error

func (f spaceCreatorFunc) Create(
	_ context.Context,
	authority syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, error) {
	return habitat_syntax.ConstructSpaceURI(authority, spaceType, skey),
		f(authority, spaceType, policy)
}

type emailFixture struct {
	resolver   *EmailResolver
	inboxes    *fakeInboxes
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
	emailStore := emaildomain.NewStore(db)
	org, err := atgrp.NewProvisioner(db, spacesStore, h).CreateGroup(
		t.Context(), atgrp.CreateGroupInput{
			Handle: "acme", About: atgrp_api.OrgAtgrpAbout{DisplayName: "acme"},
		},
	)
	require.NoError(t, err)
	require.NoError(t, emailStore.CreateDomainMapping(
		t.Context(), "acme.com", org, emaildomain.LoginMethodGoogle,
	))
	inboxes := &fakeInboxes{}
	resolver := NewEmailResolver(db, emailStore, h)
	resolver.Spaces = func(*gorm.DB) SpaceCreator { return inboxes }
	return emailFixture{
		resolver:   resolver,
		inboxes:    inboxes,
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
	ident, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.Equal(t, syntax.Handle("alice-acme.example.com"), ident.Handle)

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
	alice, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	bob, err := f.resolver.ResolveEmailIdentity(t.Context(), "bob@acme.com")
	require.NoError(t, err)
	require.NotEqual(t, alice.DID, bob.DID)
	require.Equal(t, 0, f.memberships(t))
}

func TestEmailResolverReturningMember(t *testing.T) {
	f := newEmailFixture(t)
	first, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@acme.com")
	require.NoError(t, err)

	// Differently-cased input normalizes to the same email.
	email, err := emaildomain.ParseEmail("Alice@ACME.com")
	require.NoError(t, err)
	again, err := f.resolver.ResolveEmailIdentity(t.Context(), email)
	require.NoError(t, err)
	require.Equal(t, first.DID, again.DID)
	require.Equal(t, 0, f.memberships(t))
}

// An email at a domain mapped to no org gets a personal identity labeled by
// its whole domain, like one at a personal domain.
func TestEmailResolverUnmappedDomain(t *testing.T) {
	f := newEmailFixture(t)
	ident, err := f.resolver.ResolveEmailIdentity(t.Context(), "plan@regal-wedding.com")
	require.NoError(t, err)
	require.Equal(t, syntax.Handle("plan-regal-wedding-com.example.com"), ident.Handle)

	did, ok, err := f.emailStore.GetDID(t.Context(), "plan@regal-wedding.com")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, ident.DID, did)

	// It joins no org by signing in.
	_, ok, err = f.emailStore.GetOrgDID(t.Context(), ident.DID)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, 0, f.memberships(t))
}

// A personal email belongs to no org, but still has an identity as soon as
// anyone asks about it, so it can be invited before its owner ever signs in.
func TestEmailResolverPersonalEmail(t *testing.T) {
	f := newEmailFixture(t)
	ident, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@gmail.com")
	require.NoError(t, err)
	require.Equal(t, syntax.Handle("alice-gmail.example.com"), ident.Handle)

	did, ok, err := f.emailStore.GetDID(t.Context(), "alice@gmail.com")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, ident.DID, did)

	// It joins no org by signing in.
	_, ok, err = f.emailStore.GetOrgDID(t.Context(), ident.DID)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, 0, f.memberships(t))

	again, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@gmail.com")
	require.NoError(t, err)
	require.Equal(t, ident.DID, again.DID)
}

// Groups write invites into the invitee's inbox, so a minted identity gets
// one at once: its owner may not sign in until long after they are invited.
func TestEmailResolverCreatesInbox(t *testing.T) {
	for _, email := range []emaildomain.Email{"alice@acme.com", "alice@gmail.com"} {
		t.Run(string(email), func(t *testing.T) {
			f := newEmailFixture(t)
			ident, err := f.resolver.ResolveEmailIdentity(t.Context(), email)
			require.NoError(t, err)
			require.Equal(
				t, []habitat_syntax.SpaceURI{atgrp.InboxSpace(ident.DID)}, f.inboxes.created,
			)
			require.True(t, atgrp.IsInboxPolicy(f.inboxes.policy))

			// Only minting creates it.
			_, err = f.resolver.ResolveEmailIdentity(t.Context(), email)
			require.NoError(t, err)
			require.Len(t, f.inboxes.created, 1)
		})
	}
}

// An identity whose inbox couldn't be created is not left behind without
// one: the lookup fails, and the next one mints again.
func TestEmailResolverInboxFailureMintsNothing(t *testing.T) {
	f := newEmailFixture(t)
	f.inboxes.err = errors.New("no inbox")
	_, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@gmail.com")
	require.ErrorContains(t, err, "no inbox")
	_, ok, err := f.emailStore.GetDID(t.Context(), "alice@gmail.com")
	require.NoError(t, err)
	require.False(t, ok)

	f.inboxes.err = nil
	ident, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@gmail.com")
	require.NoError(t, err)
	require.Equal(t, syntax.Handle("alice-gmail.example.com"), ident.Handle)
}

func TestEmailResolverHandleCollision(t *testing.T) {
	f := newEmailFixture(t)
	alice, err := f.resolver.ResolveEmailIdentity(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	// "a.lice" sanitizes to the same "alice" handle prefix.
	other, err := f.resolver.ResolveEmailIdentity(t.Context(), "a.lice@acme.com")
	require.NoError(t, err)
	require.NotEqual(t, alice.DID, other.DID)
	require.Regexp(t, `^alice[0-9a-f]{8}-acme\.example\.com$`, other.Handle.String())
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
			results[i], errs[i] = f.resolver.ResolveEmailIdentity(t.Context(), "alice@acme.com")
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
	var out atproto.IdentityDefs_IdentityInfo
	code := httpx_testutil.NewTestXRPCClient(t).Query(
		emailServer(f).ResolveIdentity,
		url.Values{"identifier": []string{"alice@acme.com"}},
		&out,
	)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "alice-acme.example.com", out.Handle)
	// Resolving the identity alone must not enroll it in the org.
	member, err := f.groups.IsMember(t.Context(), f.org, syntax.DID(out.Did))
	require.NoError(t, err)
	require.False(t, member)
}

func TestResolveHandleEmail(t *testing.T) {
	f := newEmailFixture(t)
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

// A member's handle is one DNS label, "<name>-<org>", so the name derived
// from a long email is cut to what the org's handle leaves, with room for the
// suffix a second member of the same name gets.
func TestMintMemberIdentityFitsLabel(t *testing.T) {
	f := newEmailFixture(t)
	org := strings.Repeat("o", 32)
	email, err := emaildomain.ParseEmail(strings.Repeat("a", 60) + "@acme.com")
	require.NoError(t, err)

	first, err := mintMemberIdentity(t.Context(), f.hive, email, org)
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("a", 22)+"-"+org+".example.com", first.Handle.String())

	second, err := mintMemberIdentity(t.Context(), f.hive, email, org)
	require.NoError(t, err)
	label, _, _ := strings.Cut(second.Handle.String(), ".")
	require.Len(t, label, hive.MaxLabelLen)

	_, err = mintMemberIdentity(t.Context(), f.hive, email, strings.Repeat("o", 60))
	require.Error(t, err)
}
