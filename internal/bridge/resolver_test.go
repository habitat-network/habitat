package bridge_test

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/hive"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// newResolver returns a link resolver over env's stores and a fake minter
// whose calls the test can count.
func newResolver(env *bridgetest.Env) (bridge.Resolver, *bridgetest.FakeMinter) {
	minter := bridgetest.NewFakeMinter(env.Emails)
	return bridge.NewLinkResolver(env.Links, env.Emails, minter), minter
}

func requireResolves(
	t *testing.T, r bridge.Resolver, group syntax.DID, p bridge.Principal, want syntax.DID,
) {
	t.Helper()
	did, ok, err := r.Resolve(t.Context(), group, p)
	require.NoError(t, err)
	require.True(t, ok, "%s should resolve", p)
	require.Equal(t, want, did)
}

func requireUnresolved(t *testing.T, r bridge.Resolver, group syntax.DID, p bridge.Principal) {
	t.Helper()
	did, ok, err := r.Resolve(t.Context(), group, p)
	require.NoError(t, err)
	require.False(t, ok, "%s should not resolve", p)
	require.Empty(t, did)
}

// newOtherOrg makes a second group on env's database, owning domain.
func newOtherOrg(t *testing.T, env *bridgetest.Env, handle, domain string) syntax.DID {
	t.Helper()
	hve, err := hive.NewHive("example.com", "pear.example.com", env.DB)
	require.NoError(t, err)
	other, err := atgrp.NewProvisioner(env.DB, env.Spaces, hve).CreateGroup(t.Context(),
		atgrp.CreateGroupInput{
			Handle:  handle,
			Creator: "did:plc:otheradmin",
			About:   atgrp_api.OrgAtgrpAbout{DisplayName: handle},
		})
	require.NoError(t, err)
	require.NoError(t, env.Emails.CreateDomainMapping(t.Context(), domain, other,
		emaildomain.LoginMethodGoogle))
	return other
}

func TestResolveEmailByLink(t *testing.T) {
	env := bridgetest.NewEnv(t)
	r, minter := newResolver(env)
	// A link outside the group's domain, to a DID the email store does not
	// know: only the link can resolve it.
	p := emailPrincipal("ana.personal@gmail.com")
	require.NoError(t, env.Links.Put(t.Context(), newLink(env, p, env.Ana.DID)))

	requireResolves(t, r, env.Group, emailPrincipal("Ana.Personal@GMAIL.com"), env.Ana.DID)
	require.Zero(t, minter.Calls())
}

func TestResolveAccountByLink(t *testing.T) {
	env := bridgetest.NewEnv(t)
	r, _ := newResolver(env)
	p := accountPrincipal("slack", "U1")
	require.NoError(t, env.Links.Put(t.Context(), newLink(env, p, env.Bo.DID)))
	requireResolves(t, r, env.Group, p, env.Bo.DID)
}

func TestResolveUnlinkedAccountIsFalse(t *testing.T) {
	env := bridgetest.NewEnv(t)
	r, minter := newResolver(env)
	// Linked in another source, and in no source at all.
	require.NoError(t, env.Links.Put(t.Context(),
		newLink(env, accountPrincipal("github", "U1"), env.Bo.DID)))
	requireUnresolved(t, r, env.Group, accountPrincipal("slack", "U1"))
	requireUnresolved(t, r, env.Group, bridge.Principal{Kind: bridge.PrincipalAccount, Value: "U1"})
	require.Zero(t, minter.Calls())
}

func TestResolveInvalidPrincipalIsFalse(t *testing.T) {
	env := bridgetest.NewEnv(t)
	r, minter := newResolver(env)
	for name, p := range map[string]bridge.Principal{
		"unknown kind":      {Kind: "phone", Value: "555"},
		"not an email":      emailPrincipal("ana"),
		"email with source": {Kind: bridge.PrincipalEmail, Source: "x", Value: "a@acme.test"},
		"colon in source":   accountPrincipal("a:b", "U1"),
	} {
		t.Run(name, func(t *testing.T) { requireUnresolved(t, r, env.Group, p) })
	}
	require.Zero(t, minter.Calls())
	require.Empty(t, linkRows(t, env))
}

func TestResolveDomainEmailMintsAndLinks(t *testing.T) {
	env := bridgetest.NewEnv(t)
	r, minter := newResolver(env)
	p := emailPrincipal("new@" + bridgetest.Domain)

	did, ok, err := r.Resolve(t.Context(), env.Group, p)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 1, minter.Calls())
	provisioned, ok, err := env.Emails.GetDID(t.Context(), "new@"+bridgetest.Domain)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, provisioned, did)

	row, ok, err := env.Links.Lookup(t.Context(), env.Group, p)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, did, row.DID)
	require.Equal(t, bridge.MethodDomain, row.Method)
	require.Empty(t, row.Issuer)
	require.False(t, row.At.IsZero())

	// The second call reads the link: no mint, and no write.
	jobs := linkChangedJobs(t, env)
	requireResolves(t, r, env.Group, p, did)
	require.Equal(t, 1, minter.Calls())
	require.Equal(t, jobs, linkChangedJobs(t, env))
	require.Len(t, linkRows(t, env), 1)
}

func TestResolveExistingMemberEmailWritesDomainLink(t *testing.T) {
	env := bridgetest.NewEnv(t)
	r, minter := newResolver(env)
	p := emailOf(env.Ana)

	requireResolves(t, r, env.Group, p, env.Ana.DID)
	require.Zero(t, minter.Calls())
	row, ok, err := env.Links.Lookup(t.Context(), env.Group, p)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, env.Ana.DID, row.DID)
	require.Equal(t, bridge.MethodDomain, row.Method)

	// Resolving again writes nothing more: the record is not rewritten.
	rows := linkRows(t, env)
	rev := identityRepoRev(t, env)
	requireResolves(t, r, env.Group, p, env.Ana.DID)
	require.Equal(t, rows, linkRows(t, env))
	require.Equal(t, rev, identityRepoRev(t, env))
}

// identityRepoRev returns every link record as stored, revision included,
// which a rewrite of any link would change.
func identityRepoRev(t *testing.T, env *bridgetest.Env) []map[string]any {
	t.Helper()
	var rows []map[string]any
	require.NoError(t, env.DB.Table("space_records").
		Where("collection = ?", habitat_syntax.IdentityLinkCollection.String()).
		Order("rkey").Find(&rows).Error)
	return rows
}

func TestResolveOtherOrgsDomainIsFalse(t *testing.T) {
	env := bridgetest.NewEnv(t)
	r, minter := newResolver(env)
	newOtherOrg(t, env, "other", "other.test")

	for _, email := range []string{"x@other.test", "x@unmapped.test"} {
		requireUnresolved(t, r, env.Group, emailPrincipal(email))
	}
	require.Zero(t, minter.Calls())
	require.Empty(t, linkRows(t, env))
	_, ok, err := env.Emails.GetDID(t.Context(), "x@other.test")
	require.NoError(t, err)
	require.False(t, ok, "nothing is minted for another org's email")
}

// An email at the group's domain that was provisioned under another org, or
// as a personal email, is that org's: the resolver neither links nor mints
// it.
func TestResolveEmailProvisionedElsewhereIsFalse(t *testing.T) {
	env := bridgetest.NewEnv(t)
	r, minter := newResolver(env)
	other := newOtherOrg(t, env, "other", "other.test")
	elsewhere := emaildomain.Email("moved@" + bridgetest.Domain)
	require.NoError(t, env.Emails.Provision(t.Context(), elsewhere, other, "did:plc:moved"))
	personal := emaildomain.Email("solo@" + bridgetest.Domain)
	require.NoError(t, env.Emails.Provision(t.Context(), personal, "", "did:plc:solo"))

	requireUnresolved(t, r, env.Group, emailPrincipal(string(elsewhere)))
	requireUnresolved(t, r, env.Group, emailPrincipal(string(personal)))
	require.Zero(t, minter.Calls())
	require.Empty(t, linkRows(t, env))
}

// otherOrgMinter returns an identity provisioned under another org, as
// identity.EmailResolver does for an email provisioned concurrently while
// its domain moved.
type otherOrgMinter struct {
	emails *emaildomain.Store
	org    syntax.DID
}

func (m otherOrgMinter) ResolveEmailIdentity(
	ctx context.Context, email emaildomain.Email,
) (*identity.Identity, error) {
	did := syntax.DID("did:plc:racer")
	if err := m.emails.Provision(ctx, email, m.org, did); err != nil {
		return nil, err
	}
	return &identity.Identity{DID: did}, nil
}

func TestResolveMintedForAnotherOrgIsFalse(t *testing.T) {
	env := bridgetest.NewEnv(t)
	other := newOtherOrg(t, env, "other", "other.test")
	r := bridge.NewLinkResolver(env.Links, env.Emails,
		otherOrgMinter{emails: env.Emails, org: other})

	requireUnresolved(t, r, env.Group, emailPrincipal("new@"+bridgetest.Domain))
	require.Empty(t, linkRows(t, env))
}

func TestKitResolveNonMemberLinkIsFalse(t *testing.T) {
	env := bridgetest.NewEnv(t)
	p := accountPrincipal("slack", "UDEE")
	require.NoError(t, env.Links.Put(t.Context(), newLink(env, p, env.Dee.DID)))
	_, ok, err := env.Kit().Identity().Resolve(t.Context(), p)
	require.NoError(t, err)
	require.False(t, ok)

	// Once Dee joins, the same link resolves.
	env.AddMember(env.Dee.DID)
	m, ok, err := env.Kit().Identity().Resolve(t.Context(), p)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, env.Dee.DID, m.DID())
}

// A domain link minted for someone before they join grants nothing.
func TestKitResolveMintedNonMemberIsFalse(t *testing.T) {
	env := bridgetest.NewEnv(t)
	p := emailPrincipal("fresh@" + bridgetest.Domain)
	_, ok, err := env.Kit().Identity().Resolve(t.Context(), p)
	require.NoError(t, err)
	require.False(t, ok)
	row, ok, err := env.Links.Lookup(t.Context(), env.Group, p)
	require.NoError(t, err)
	require.True(t, ok, "the domain link is written even though it grants nothing yet")
	require.Equal(t, bridge.MethodDomain, row.Method)
}

func TestResolveAnyPrefersFirst(t *testing.T) {
	env := bridgetest.NewEnv(t)
	account := accountPrincipal("slack", "U1")
	require.NoError(t, env.Links.Put(t.Context(), newLink(env, account, env.Ana.DID)))

	m, by, ok, err := env.Kit().Identity().ResolveAny(t.Context(), account, emailOf(env.Bo))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, env.Ana.DID, m.DID())
	require.Equal(t, account, by)
}

func TestResolveAnySkipsNonMembers(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	unlinked := accountPrincipal("slack", "U9")

	m, by, ok, err := k.Identity().ResolveAny(t.Context(), unlinked, emailOf(env.Dee),
		emailOf(env.Bo))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, env.Bo.DID, m.DID())
	require.Equal(t, emailOf(env.Bo), by)

	_, by, ok, err = k.Identity().ResolveAny(t.Context(), unlinked, emailOf(env.Dee))
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, bridge.Principal{}, by)

	_, _, ok, err = k.Identity().ResolveAny(t.Context())
	require.NoError(t, err)
	require.False(t, ok)
}

func TestAttestOIDCWritesLink(t *testing.T) {
	env := bridgetest.NewEnv(t)
	require.NoError(t, env.Links.AttestOIDC(t.Context(), env.Group, env.Ana.DID,
		"Ana@ACME.test", "https://accounts.google.com"))
	row, ok, err := env.Links.Lookup(t.Context(), env.Group, emailOf(env.Ana))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, env.Ana.DID, row.DID)
	require.Equal(t, bridge.MethodOIDC, row.Method)
	require.Equal(t, "https://accounts.google.com", row.Issuer)
}

// A fenced job resolves nothing: it neither mints an identity nor writes a
// link, whatever it is asked to resolve.
func TestKitResolveIsFenced(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	linked := accountPrincipal("slack", "U1")
	require.NoError(t, env.Links.Put(t.Context(), newLink(env, linked, env.Ana.DID)))
	before := env.Snapshot()
	env.CloseFence()

	fresh := emailPrincipal("fresh@" + bridgetest.Domain)
	for name, p := range map[string]bridge.Principal{
		"unlinked group-domain email": fresh,
		"provisioned member email":    emailOf(env.Bo),
		"linked account":              linked,
	} {
		t.Run(name, func(t *testing.T) {
			_, ok, err := k.Identity().Resolve(t.Context(), p)
			require.ErrorIs(t, err, bridge.ErrFenced)
			require.False(t, ok)
		})
	}
	_, _, ok, err := k.Identity().ResolveAny(t.Context(), fresh, linked)
	require.ErrorIs(t, err, bridge.ErrFenced)
	require.False(t, ok)

	require.Zero(t, env.Minter.Calls())
	_, ok, err = env.Emails.GetDID(t.Context(), "fresh@"+bridgetest.Domain)
	require.NoError(t, err)
	require.False(t, ok, "nothing is minted")
	require.Equal(t, before, env.Snapshot(), "no link record and no index row")
}

// signInDuringMint is a minter during whose call the email's owner signs in,
// so an oidc link lands between the resolver's lookup and its write.
type signInDuringMint struct {
	*bridgetest.FakeMinter
	env *bridgetest.Env
}

func (m signInDuringMint) ResolveEmailIdentity(
	ctx context.Context, email emaildomain.Email,
) (*identity.Identity, error) {
	ident, err := m.FakeMinter.ResolveEmailIdentity(ctx, email)
	if err != nil {
		return nil, err
	}
	err = m.env.Links.AttestOIDC(ctx, m.env.Group, ident.DID, email, "https://accounts.google.com")
	return ident, err
}

// The resolver's domain link never replaces a link written meanwhile.
func TestResolveKeepsLinkWrittenMeanwhile(t *testing.T) {
	env := bridgetest.NewEnv(t)
	r := bridge.NewLinkResolver(env.Links, env.Emails,
		signInDuringMint{FakeMinter: bridgetest.NewFakeMinter(env.Emails), env: env})
	p := emailPrincipal("new@" + bridgetest.Domain)

	did, ok, err := r.Resolve(t.Context(), env.Group, p)
	require.NoError(t, err)
	require.True(t, ok)
	row, ok, err := env.Links.Lookup(t.Context(), env.Group, p)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, did, row.DID)
	require.Equal(t, bridge.MethodOIDC, row.Method, "the sign-in's link stands")
}

func TestPutIfAbsent(t *testing.T) {
	env := bridgetest.NewEnv(t)
	p := emailOf(env.Ana)
	first := newLink(env, p, env.Ana.DID)
	written, err := env.Links.PutIfAbsent(t.Context(), first)
	require.NoError(t, err)
	require.True(t, written)

	rows, rev := linkRows(t, env), identityRepoRev(t, env)
	second := newLink(env, p, env.Bo.DID)
	second.Method = bridge.MethodDomain
	written, err = env.Links.PutIfAbsent(t.Context(), second)
	require.NoError(t, err)
	require.False(t, written)
	require.Equal(t, rows, linkRows(t, env))
	require.Equal(t, rev, identityRepoRev(t, env))

	_, err = env.Links.PutIfAbsent(t.Context(), newLink(env, emailPrincipal("bad"), env.Bo.DID))
	require.ErrorIs(t, err, bridge.ErrInvalidPrincipal)
}
