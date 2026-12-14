package identity

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/hive"
)

const (
	// handlePrefixMaxLen leaves room within hive's 50-char handle prefix
	// limit for an 8-char collision suffix.
	handlePrefixMaxLen = 42
	// mintAttempts bounds retries when a generated handle is already taken.
	mintAttempts = 5
)

// EmailResolver resolves an email to the habitat identity provisioned for it.
// Anyone may look an email up, so a lookup never mints one. An email gets an
// identity when it is invited or creates an org (see Provision), or, if its
// domain is mapped to an org (see emaildomain.Store.CreateDomainMapping), when
// its owner first signs in (see ProvisionSignedIn).
//
// Minting only reserves a DID and records the email->DID mapping; it does NOT
// add the identity to an org, which login.Router.Exchange does.
type EmailResolver struct {
	db         *gorm.DB
	emailStore *emaildomain.Store
	hive       hive.Hive
}

func NewEmailResolver(
	db *gorm.DB,
	emailStore *emaildomain.Store,
	h hive.Hive,
) *EmailResolver {
	return &EmailResolver{db: db, emailStore: emailStore, hive: h}
}

// WithTx returns a copy of the resolver whose operations run on tx.
func (r *EmailResolver) WithTx(tx *gorm.DB) *EmailResolver {
	return &EmailResolver{
		db: tx, emailStore: r.emailStore.WithTx(tx), hive: r.hive.WithTx(tx),
	}
}

// Provision returns the identity provisioned for email, minting one if it has
// none. The caller has decided that email should have an identity: it is being
// invited, or is creating an org. An email at a mapped domain is provisioned as
// looking it up would; any other is named under the org under, and belongs to
// no org until it is admitted to one.
func (r *EmailResolver) Provision(
	ctx context.Context,
	email emaildomain.Email,
	under syntax.DID,
) (*identity.Identity, error) {
	if _, _, mapped, err := r.emailStore.LookupDomain(ctx, email.Domain()); err != nil {
		return nil, fmt.Errorf("lookup email domain: %w", err)
	} else if mapped {
		return r.ProvisionSignedIn(ctx, email)
	}
	if ident, ok, err := r.lookupProvisioned(ctx, email); err != nil || ok {
		return ident, err
	}
	return r.mint(ctx, email, under, "")
}

// ResolveEmailIdentity returns the identity provisioned for email. If it has
// none, it returns emaildomain.ErrNotProvisioned when email's domain is mapped to an
// org, and identity.ErrDIDNotFound otherwise.
func (r *EmailResolver) ResolveEmailIdentity(
	ctx context.Context,
	email emaildomain.Email,
) (*identity.Identity, error) {
	if ident, ok, err := r.lookupProvisioned(ctx, email); err != nil || ok {
		return ident, err
	}
	_, _, mapped, err := r.emailStore.LookupDomain(ctx, email.Domain())
	if err != nil {
		return nil, fmt.Errorf("lookup email domain: %w", err)
	}
	if !mapped {
		return nil, identity.ErrDIDNotFound
	}
	return nil, emaildomain.ErrNotProvisioned
}

// ProvisionSignedIn returns the identity provisioned for email, minting one if
// it has none and its domain is mapped to an org. The caller has checked that
// email belongs to whoever is asking, by signing them in. It returns
// identity.ErrDIDNotFound for an email without either.
func (r *EmailResolver) ProvisionSignedIn(
	ctx context.Context,
	email emaildomain.Email,
) (*identity.Identity, error) {
	if ident, ok, err := r.lookupProvisioned(ctx, email); err != nil || ok {
		return ident, err
	}
	orgDID, _, ok, err := r.emailStore.LookupDomain(ctx, email.Domain())
	if err != nil {
		return nil, fmt.Errorf("lookup email domain: %w", err)
	}
	if !ok {
		return nil, identity.ErrDIDNotFound
	}
	return r.mint(ctx, email, orgDID, orgDID)
}

// mint mints an identity for email named under the org under, and records it
// as joining the org joins at sign-in, or none if joins is empty.
func (r *EmailResolver) mint(
	ctx context.Context,
	email emaildomain.Email,
	under, joins syntax.DID,
) (*identity.Identity, error) {
	orgIdent, err := r.hive.LookupDID(ctx, under)
	if err != nil {
		return nil, fmt.Errorf("lookup org identity: %w", err)
	}
	// Org handles are a single label minted as "<label>.<memberDomain>";
	// members are minted beneath it, e.g. "alice.acme.<memberDomain>".
	orgLabel, _, _ := strings.Cut(orgIdent.Handle.String(), ".")

	var minted *identity.Identity
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ident, err := mintMemberIdentity(ctx, r.hive.WithTx(tx), email, orgLabel)
		if err != nil {
			return err
		}
		if err := r.emailStore.WithTx(tx).Provision(ctx, email, joins, ident.DID); err != nil {
			return err
		}
		minted = ident
		return nil
	})
	if errors.Is(err, emaildomain.ErrEmailProvisioned) {
		// A concurrent first sign-in for the same email won; ours rolled
		// back, so return theirs.
		ident, ok, err := r.lookupProvisioned(ctx, email)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("email %s provisioned concurrently but not found", email)
		}
		return ident, nil
	}
	if err != nil {
		return nil, fmt.Errorf("provision %s: %w", email, err)
	}
	return minted, nil
}

// lookupProvisioned returns the identity email was already provisioned as,
// if any.
func (r *EmailResolver) lookupProvisioned(
	ctx context.Context,
	email emaildomain.Email,
) (*identity.Identity, bool, error) {
	did, ok, err := r.emailStore.GetDID(ctx, email)
	if err != nil {
		return nil, false, fmt.Errorf("get provisioned did: %w", err)
	}
	if !ok {
		return nil, false, nil
	}
	ident, err := r.hive.LookupDID(ctx, did)
	if err != nil {
		return nil, false, fmt.Errorf("lookup provisioned identity: %w", err)
	}
	return ident, true, nil
}

// mintMemberIdentity mints an identity under orgLabel whose handle is
// derived from email's local part, adding a random suffix if that's taken.
func mintMemberIdentity(
	ctx context.Context,
	h hive.Hive,
	email emaildomain.Email,
	orgLabel string,
) (*identity.Identity, error) {
	base := handlePrefix(email.LocalPart())
	candidate := base
	for range mintAttempts {
		ident, err := h.MintIdentity(ctx, candidate, orgLabel)
		if err == nil {
			return ident, nil
		}
		if !errors.Is(err, hive.ErrNotCreated) {
			return nil, fmt.Errorf("mint member identity: %w", err)
		}
		suffix := make([]byte, 4)
		if _, err := rand.Read(suffix); err != nil {
			return nil, fmt.Errorf("generate handle suffix: %w", err)
		}
		candidate = base + hex.EncodeToString(suffix)
	}
	return nil, fmt.Errorf(
		"mint member identity for %s: handle taken after %d attempts",
		email,
		mintAttempts,
	)
}

// handlePrefix keeps only the characters hive allows in a handle prefix
// ([a-z0-9], since email is already lowercased), falling back to "member"
// when none remain.
func handlePrefix(localPart string) string {
	var b strings.Builder
	for _, c := range localPart {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
		}
		if b.Len() == handlePrefixMaxLen {
			break
		}
	}
	if b.Len() == 0 {
		return "member"
	}
	return b.String()
}
