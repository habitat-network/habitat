package signin

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/emaildomain"
)

// EmailIdentityResolver resolves a work email typed as a login hint to the
// identity provisioned for it (see identity.EmailResolver).
type EmailIdentityResolver interface {
	ResolveEmailIdentity(ctx context.Context, email emaildomain.Email) (*identity.Identity, error)
}

// Resolve returns the account typed names: a handle, a DID or, given an email
// resolver, a work email. It is "" with no error for anything else.
func (s *Service) Resolve(ctx context.Context, typed string) (syntax.DID, error) {
	if typed == "" {
		return "", nil
	}
	if atid, err := syntax.ParseAtIdentifier(typed); err == nil {
		id, err := s.directory.Lookup(ctx, atid)
		if err != nil {
			return "", fmt.Errorf("failed to lookup handle: %w", err)
		}
		return id.DID, nil
	}
	// A work email resolves (minting on first sight) to the identity
	// provisioned for it in its domain's org; see identity.EmailResolver.
	if email, err := emaildomain.ParseEmail(typed); err == nil && s.emailResolver != nil {
		id, err := s.emailResolver.ResolveEmailIdentity(ctx, email)
		if err != nil {
			return "", fmt.Errorf("failed to resolve email: %w", err)
		}
		return id.DID, nil
	}
	return "", nil
}
