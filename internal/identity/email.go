package identity

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/hive"
)

const (
	// collisionSuffixLen is the length of the random suffix a derived handle
	// prefix gets when the plain one is taken.
	collisionSuffixLen = 8
	// handlePrefixMaxLen leaves room within hive's 50-char handle prefix
	// limit for the collision suffix.
	handlePrefixMaxLen = 50 - collisionSuffixLen
	// mintAttempts bounds retries when a generated handle is already taken.
	mintAttempts = 5
)

// EmailResolver resolves a work email to the habitat identity provisioned
// for it, minting one on first sight (see
// emaildomain.Store.CreateDomainMapping). Minting only reserves a DID and
// records the email->DID mapping; it does NOT add the identity to the org.
// That only happens once the user actually completes sign-in with that
// email (see login.Router.Exchange) — otherwise resolving a mistyped or
// unowned email (e.g. while an OAuth client is merely rendering a login
// screen) would silently enroll a ghost member.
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

// ResolveEmailIdentity returns the identity provisioned for email, minting
// one if email's domain is mapped to an org and email hasn't been seen
// before. It returns identity.ErrDIDNotFound if the domain isn't mapped.
// Minting alone does not add the identity to the org; see EmailResolver's
// doc comment.
func (r *EmailResolver) ResolveEmailIdentity(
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
	orgIdent, err := r.hive.LookupDID(ctx, orgDID)
	if err != nil {
		return nil, fmt.Errorf("lookup org identity: %w", err)
	}
	// Org handles are a single label minted as "<label>.<memberDomain>";
	// members are minted beside it, e.g. "alice-acme.<memberDomain>".
	orgLabel, _, _ := strings.Cut(orgIdent.Handle.String(), ".")

	var minted *identity.Identity
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ident, err := mintMemberIdentity(ctx, r.hive.WithTx(tx), email, orgLabel)
		if err != nil {
			return err
		}
		if err := r.emailStore.WithTx(tx).Provision(ctx, email, orgDID, ident.DID); err != nil {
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
	// The member's whole label, "<prefix>-<org>", has to fit in a DNS label
	// even after a collision suffix.
	room := hive.MaxLabelLen - len(hive.MemberLabel("", orgLabel)) - collisionSuffixLen
	if room < 1 {
		return nil, fmt.Errorf(
			"mint member identity for %s: org handle %q leaves no room for a member's name",
			email, orgLabel,
		)
	}
	base := handlePrefix(email.LocalPart(), min(room, handlePrefixMaxLen))
	candidate := base
	for range mintAttempts {
		ident, err := h.MintIdentity(ctx, candidate, orgLabel)
		if err == nil {
			return ident, nil
		}
		if !errors.Is(err, hive.ErrNotCreated) {
			return nil, fmt.Errorf("mint member identity: %w", err)
		}
		suffix := make([]byte, collisionSuffixLen/2)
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
// when none remain, and at most maxLen of them.
func handlePrefix(localPart string, maxLen int) string {
	var b strings.Builder
	for _, c := range localPart {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
		}
		if b.Len() == maxLen {
			break
		}
	}
	if b.Len() == 0 {
		return "member"
	}
	return b.String()
}
