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
