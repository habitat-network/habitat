package signin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/emaildomain"
)

// EmailIdentityResolver resolves a work email typed as a login hint to the
// identity provisioned for it (see identity.EmailResolver).
type EmailIdentityResolver interface {
	ResolveEmailIdentity(ctx context.Context, email emaildomain.Email) (*identity.Identity, error)
}

// The messages a handle form shows beside its field.
const (
	// MsgAccountNotFound is for a handle, DID or email that names no account.
	// The authorization endpoint shows it too, for a login hint.
	MsgAccountNotFound = "We couldn't find that account. Check the handle and try again."

	msgNothingTyped = "Enter your handle."
	msgOrganization = "Sign in as a person, not an organization."
	msgCannotStart  = "Couldn't sign in with that handle. Check it and try again."
)

// StartMessage is what a handle form shows beside its field when Start fails
// with err.
func StartMessage(err error) string {
	if errors.Is(err, ErrOrganization) {
		return msgOrganization
	}
	return msgCannotStart
}

// ReadHandle resolves what someone typed in a handle form: a handle, with or
// without its @, a DID or a work email. If it names no account, message is what
// to show beside the field, and did is empty.
func (s *Service) ReadHandle(
	ctx context.Context, typed string,
) (did syntax.DID, message string) {
	name := strings.TrimPrefix(strings.TrimSpace(typed), "@")
	if name == "" {
		return "", msgNothingTyped
	}
	did, err := s.Resolve(ctx, name)
	if err != nil || did == "" {
		return "", MsgAccountNotFound
	}
	return did, ""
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
