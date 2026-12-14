package identity

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/utils"
)

// EmailDirectory resolves identities through a base directory and, when an
// EmailResolver is configured, also resolves work emails in place of a handle
// (minting an identity on first sight). Identities are returned exactly as the
// base directory resolves them.
type EmailDirectory struct {
	identity.Directory
	emailResolver *EmailResolver
}

// NewEmailDirectory constructs an EmailDirectory over base.
func NewEmailDirectory(
	base identity.Directory,
	opts ...utils.Opt[EmailDirectory],
) *EmailDirectory {
	dir := utils.ResolveOptions(EmailDirectory{Directory: base}, opts)
	return &dir
}

// WithEmailResolver lets the directory resolve a work email in place of a
// handle, minting an identity on first sight (see EmailResolver). Without it,
// email identifiers are rejected.
func WithEmailResolver(r *EmailResolver) utils.Opt[EmailDirectory] {
	return func(d *EmailDirectory) {
		d.emailResolver = r
	}
}

// LookupEmail resolves a work email, minting an identity on first sight. It
// returns identity.ErrInvalidHandle when no EmailResolver is configured and
// identity.ErrDIDNotFound for an email that gets no identity (see EmailResolver).
func (d *EmailDirectory) LookupEmail(
	ctx context.Context,
	email emaildomain.Email,
) (*identity.Identity, error) {
	if d.emailResolver == nil {
		return nil, identity.ErrInvalidHandle
	}
	return d.emailResolver.ResolveEmailIdentity(ctx, email)
}

// LookupIdentifier resolves an identifier string as an at-identifier (DID or
// handle) or, failing that, as a work email. It returns
// identity.ErrInvalidHandle for input that is neither, or for a valid email
// when no EmailResolver is configured; identity.ErrHandleNotFound for an
// at-identifier the base directory can't resolve; and identity.ErrDIDNotFound
// for a valid email that gets no identity (surfaced from LookupEmail).
func (d *EmailDirectory) LookupIdentifier(
	ctx context.Context,
	identifier string,
) (*identity.Identity, error) {
	if atid, err := syntax.ParseAtIdentifier(identifier); err == nil {
		return d.Lookup(ctx, atid)
	}
	if email, err := emaildomain.ParseEmail(identifier); err == nil {
		return d.LookupEmail(ctx, email)
	}
	return nil, identity.ErrInvalidHandle
}
