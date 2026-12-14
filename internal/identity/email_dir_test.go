package identity

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/emaildomain"
)

func aliceBase() *identity.MockDirectory {
	base := identity.NewMockDirectory()
	base.Insert(identity.Identity{
		DID:    syntax.DID("did:web:alice.example.com"),
		Handle: syntax.Handle("alice.example.com"),
		Services: map[string]identity.ServiceEndpoint{
			"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: "https://pds.example.com"},
			"atgrp":       {Type: "AtgrpGroupHost", URL: "https://other.example.com"},
		},
	})
	return base
}

func TestEmailDirectoryKeepsRealPDS(t *testing.T) {
	dir := NewEmailDirectory(aliceBase())

	ident, err := dir.LookupHandle(t.Context(), syntax.Handle("alice.example.com"))
	require.NoError(t, err)
	require.Equal(t, "https://pds.example.com", ident.PDSEndpoint())
	require.Equal(t, "https://other.example.com", ident.GetServiceEndpoint("atgrp"))

	ident, err = dir.LookupDID(t.Context(), syntax.DID("did:web:alice.example.com"))
	require.NoError(t, err)
	require.Equal(t, "https://pds.example.com", ident.PDSEndpoint())
}

func TestEmailDirectoryLookupIdentifierHandle(t *testing.T) {
	dir := NewEmailDirectory(aliceBase())

	ident, err := dir.LookupIdentifier(t.Context(), "alice.example.com")
	require.NoError(t, err)
	require.Equal(t, syntax.DID("did:web:alice.example.com"), ident.DID)
	require.Equal(t, "https://pds.example.com", ident.PDSEndpoint())
}

func TestEmailDirectoryLookupIdentifierDID(t *testing.T) {
	dir := NewEmailDirectory(aliceBase())

	ident, err := dir.LookupIdentifier(t.Context(), "did:web:alice.example.com")
	require.NoError(t, err)
	require.Equal(t, syntax.DID("did:web:alice.example.com"), ident.DID)
	require.Equal(t, "https://pds.example.com", ident.PDSEndpoint())
}

func TestEmailDirectoryLookupIdentifierUnknownHandle(t *testing.T) {
	dir := NewEmailDirectory(identity.NewMockDirectory())

	_, err := dir.LookupIdentifier(t.Context(), "nobody.example.com")
	require.ErrorIs(t, err, identity.ErrHandleNotFound)
}

func TestEmailDirectoryLookupIdentifierInvalid(t *testing.T) {
	dir := NewEmailDirectory(identity.NewMockDirectory())

	_, err := dir.LookupIdentifier(t.Context(), "not an identifier")
	require.ErrorIs(t, err, identity.ErrInvalidHandle)
}

func TestEmailDirectoryLookupEmailNotProvisioned(t *testing.T) {
	f := newEmailFixture(t)
	dir := NewEmailDirectory(identity.NewMockDirectory(), WithEmailResolver(f.resolver))

	_, err := dir.LookupEmail(t.Context(), "alice@acme.com")
	require.ErrorIs(t, err, emaildomain.ErrNotProvisioned)
}

func TestEmailDirectoryLookupIdentifierEmail(t *testing.T) {
	f := newEmailFixture(t)
	dir := NewEmailDirectory(identity.NewMockDirectory(), WithEmailResolver(f.resolver))
	_, err := f.resolver.ProvisionSignedIn(t.Context(), "alice@acme.com")
	require.NoError(t, err)

	ident, err := dir.LookupIdentifier(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.Equal(t, syntax.Handle("alice.acme.example.com"), ident.Handle)
}

func TestEmailDirectoryLookupEmailUnknownDomain(t *testing.T) {
	f := newEmailFixture(t)
	dir := NewEmailDirectory(identity.NewMockDirectory(), WithEmailResolver(f.resolver))

	_, err := dir.LookupEmail(t.Context(), "alice@other.com")
	require.ErrorIs(t, err, identity.ErrDIDNotFound)
}

func TestEmailDirectoryLookupEmailDisabled(t *testing.T) {
	dir := NewEmailDirectory(identity.NewMockDirectory())

	_, err := dir.LookupEmail(t.Context(), "alice@acme.com")
	require.ErrorIs(t, err, identity.ErrInvalidHandle)
}

func TestEmailDirectoryPassesThroughErrors(t *testing.T) {
	dir := NewEmailDirectory(identity.NewMockDirectory())

	_, err := dir.LookupHandle(t.Context(), syntax.Handle("alice.example.com"))
	require.ErrorIs(t, err, identity.ErrHandleNotFound)

	_, err = dir.LookupDID(t.Context(), syntax.DID("did:web:alice.example.com"))
	require.ErrorIs(t, err, identity.ErrDIDNotFound)
}
