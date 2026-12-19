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

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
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

// personalDomains are the public email providers whose addresses get an
// identity of their own, belonging to no org, mapped to the label their
// handles are minted under: alice@gmail.com is "alice-gmail.<memberDomain>".
// Only providers whose addresses sign in with Google belong here (see
// emaildomain.Store.GetLoginMethod).
var personalDomains = map[string]string{
	"gmail.com": "gmail",
}

// SpaceCreator creates spaces; spacepolicy.Lifecycle is the one pear uses.
type SpaceCreator interface {
	Create(
		ctx context.Context,
		authority syntax.DID,
		spaceType syntax.NSID,
		skey habitat_syntax.SpaceKey,
		policy spaces.Policy,
	) (habitat_syntax.SpaceURI, error)
}

// EmailResolver resolves an email to the habitat identity provisioned for it,
// minting one on first sight. Every email it knows how to sign in has an
// identity as far as anyone asking can tell: one at a domain mapped to an org
// (see emaildomain.Store.CreateDomainMapping), or at one of personalDomains.
// That lets a group invite someone before they have ever signed in: the invite
// waits in the inbox minted with their identity.
//
// Minting only reserves a DID, records the email->DID mapping and creates the
// identity's inbox; it does NOT add the identity to an org. That only happens
// once the user actually completes sign-in with that email (see
// login.Router.Exchange) — otherwise resolving a mistyped or unowned email
// (e.g. while an OAuth client is merely rendering a login screen) would
// silently enroll a ghost member.
type EmailResolver struct {
	db         *gorm.DB
	emailStore *emaildomain.Store
	hive       hive.Hive
	// Spaces, if set, returns the SpaceCreator that creates a minted
	// identity's inbox on tx, the transaction minting it. Without it no
	// inbox is created, and the identity can't be invited until its owner's
	// first sign-in creates one.
	Spaces func(tx *gorm.DB) SpaceCreator
}

func NewEmailResolver(
	db *gorm.DB,
	emailStore *emaildomain.Store,
	h hive.Hive,
) *EmailResolver {
	return &EmailResolver{db: db, emailStore: emailStore, hive: h}
}

// ResolveEmailIdentity returns the identity provisioned for email, minting
// one if email hasn't been seen before. An email at a domain mapped to an org
// joins that org on sign-in; any other gets a personal identity.
// Minting alone does not add the identity to an org; see EmailResolver's doc
// comment.
func (r *EmailResolver) ResolveEmailIdentity(
	ctx context.Context,
	email emaildomain.Email,
) (*identity.Identity, error) {
	if ident, ok, err := r.lookupProvisioned(ctx, email); err != nil || ok {
		return ident, err
	}
	orgDID, label, err := r.namespace(ctx, email.Domain())
	if err != nil {
		return nil, err
	}

	var minted *identity.Identity
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ident, err := mintMemberIdentity(ctx, r.hive.WithTx(tx), email, label)
		if err != nil {
			return err
		}
		if err := r.emailStore.WithTx(tx).Provision(ctx, email, orgDID, ident.DID); err != nil {
			return err
		}
		if err := r.createInbox(ctx, tx, ident.DID); err != nil {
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

// namespace returns the org an email at domain joins by signing in, and the
// label its handle is minted under. A domain mapped to no org is personal.
func (r *EmailResolver) namespace(
	ctx context.Context,
	domain string,
) (syntax.DID, string, error) {
	orgDID, _, ok, err := r.emailStore.LookupDomain(ctx, domain)
	if err != nil {
		return "", "", fmt.Errorf("lookup email domain: %w", err)
	}
	if !ok {
		label, ok := personalDomains[domain]
		if !ok {
			// Any other unmapped domain gets a personal identity too, labeled by
			// the whole domain: plan@regal-wedding.com is
			// "plan-regal-wedding-com". Org handles can't contain "-", so the
			// label can't be read as an org member's.
			label = strings.ReplaceAll(domain, ".", "-")
		}
		return "", label, nil
	}
	orgIdent, err := r.hive.LookupDID(ctx, orgDID)
	if err != nil {
		return "", "", fmt.Errorf("lookup org identity: %w", err)
	}
	// Org handles are a single label minted as "<label>.<memberDomain>";
	// members are minted beside it, e.g. "alice-acme.<memberDomain>".
	label, _, _ := strings.Cut(orgIdent.Handle.String(), ".")
	return orgDID, label, nil
}

// createInbox creates the inbox groups write did's invites into (see
// atgrp.InboxSpace), on tx so an identity is never minted without one.
func (r *EmailResolver) createInbox(ctx context.Context, tx *gorm.DB, did syntax.DID) error {
	if r.Spaces == nil {
		return nil
	}
	_, err := r.Spaces(tx).Create(
		ctx, did, atgrp.InboxSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublicWrite: true},
	)
	if err != nil {
		return fmt.Errorf("create inbox: %w", err)
	}
	return nil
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
