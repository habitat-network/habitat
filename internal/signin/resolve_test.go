package signin

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/emaildomain"
)

// fakeEmailResolver resolves a fixed set of emails.
type fakeEmailResolver map[emaildomain.Email]syntax.DID

func (f fakeEmailResolver) ResolveEmailIdentity(
	ctx context.Context,
	email emaildomain.Email,
) (*identity.Identity, error) {
	did, ok := f[email]
	if !ok {
		return nil, identity.ErrDIDNotFound
	}
	return &identity.Identity{DID: did}, nil
}

func TestResolveLoginHintEmail(t *testing.T) {
	alice := syntax.DID("did:web:alice.example.com")
	s := &Service{
		directory:     identity.NewMockDirectory(),
		emailResolver: fakeEmailResolver{"alice@acme.com": alice},
	}

	did, err := s.Resolve(t.Context(), "Alice@acme.com")
	require.NoError(t, err)
	require.Equal(t, alice, did)

	_, err = s.Resolve(t.Context(), "bob@other.com")
	require.ErrorIs(t, err, identity.ErrDIDNotFound)

	// Without a resolver, emails keep resolving to no subject, as before.
	s.emailResolver = nil
	did, err = s.Resolve(t.Context(), "alice@acme.com")
	require.NoError(t, err)
	require.Empty(t, did)
}

func TestReadHandle(t *testing.T) {
	directory := identity.NewMockDirectory()
	directory.Insert(identity.Identity{DID: didA, Handle: handleA})
	s := &Service{
		directory:     directory,
		emailResolver: fakeEmailResolver{"alice@acme.com": didA},
	}
	const (
		nothingTyped = "Enter your handle."
		notFound     = "We couldn't find that account. Check the handle and try again."
	)
	for _, tc := range []struct {
		typed   string
		did     syntax.DID
		message string
	}{
		{typed: handleA.String(), did: didA},
		{typed: "@" + handleA.String(), did: didA},
		{typed: "  " + handleA.String() + " ", did: didA},
		{typed: " @" + handleA.String() + " ", did: didA},
		{typed: didA.String(), did: didA},
		{typed: "alice@acme.com", did: didA},
		{typed: "", message: nothingTyped},
		{typed: "  ", message: nothingTyped},
		{typed: "@", message: nothingTyped},
		{typed: "???", message: notFound},
		{typed: "nobody.example.com", message: notFound},
		{typed: "bob@other.com", message: notFound},
	} {
		t.Run(tc.typed, func(t *testing.T) {
			did, message := s.ReadHandle(t.Context(), tc.typed)

			require.Equal(t, tc.did, did)
			require.Equal(t, tc.message, message)
		})
	}
}
