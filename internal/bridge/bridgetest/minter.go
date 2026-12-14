package bridgetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync/atomic"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/emaildomain"
)

// FakeMinter is a [bridge.EmailMinter] that behaves as
// identity.EmailResolver does without a hive: it returns the identity
// already provisioned for an email, whatever its org, and otherwise
// provisions a made-up DID under the org the email's domain is mapped to.
type FakeMinter struct {
	emails *emaildomain.Store
	calls  atomic.Int64
}

// NewFakeMinter returns a minter provisioning into emails.
func NewFakeMinter(emails *emaildomain.Store) *FakeMinter {
	return &FakeMinter{emails: emails}
}

// Calls returns how many times ResolveEmailIdentity was called.
func (m *FakeMinter) Calls() int { return int(m.calls.Load()) }

// ResolveEmailIdentity implements [bridge.EmailMinter].
func (m *FakeMinter) ResolveEmailIdentity(
	ctx context.Context, email emaildomain.Email,
) (*identity.Identity, error) {
	m.calls.Add(1)
	if did, ok, err := m.emails.GetDID(ctx, email); err != nil || ok {
		if err != nil {
			return nil, err
		}
		return &identity.Identity{DID: did}, nil
	}
	org, _, ok, err := m.emails.LookupDomain(ctx, email.Domain())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, identity.ErrDIDNotFound
	}
	sum := sha256.Sum256([]byte(email))
	did := syntax.DID("did:plc:minted" + hex.EncodeToString(sum[:8]))
	if err := m.emails.Provision(ctx, email, org, did); err != nil {
		return nil, err
	}
	return &identity.Identity{DID: did}, nil
}
