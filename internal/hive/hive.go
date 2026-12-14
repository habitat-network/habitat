package hive

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	_ "github.com/bluesky-social/indigo/atproto/auth" // register signing methods
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/did"
	"gorm.io/gorm"
)

var handlePattern = regexp.MustCompile(`^[a-zA-Z0-9]{1,50}$`)

// MaxLabelLen is the longest label DNS allows in a name, and so in a handle.
const MaxLabelLen = 63

// MemberLabelSeparator joins a member's name to its org's in the member's
// handle. Org handles can't contain it (see atgrp's validateGroupHandle), so
// a member's label never reads as some other org's.
const MemberLabelSeparator = "-"

// MemberLabel is the label a member named prefix gets under org: "alice" in
// "acme" is "alice-acme", for the handle "alice-acme.<memberDomain>". It is
// one label rather than "alice.acme" so every handle sits directly under the
// member domain, where a single wildcard certificate (*.<memberDomain>)
// covers it: a wildcard matches one label only, so a handle nested under its
// org's would need a certificate per org to resolve over HTTPS.
func MemberLabel(prefix, org string) string {
	return prefix + MemberLabelSeparator + org
}

// hive roughly stands for "habitat identity verification and enrollment" and it is an identity
// service for habitat organizations.
// This package serves org identities based on the DID spec and the did:web: method to be legible to and interoperable
// with the broader AT protocol network, but allow orgs to own the user identities and management and
// not rely on the PLC directory as a central source of failure.

type Hive interface {
	MintOrgIdentity(ctx context.Context, subdomain string) (*identity.Identity, error)
	// OrgHandleAvailable reports whether MintOrgIdentity could still mint
	// subdomain: no identity holds it yet. It reserves nothing, so a mint
	// can still find it taken (ErrNotCreated).
	OrgHandleAvailable(ctx context.Context, subdomain string) (bool, error)
	// Minting new identities for members. The handle is
	// MemberLabel(handle, subdomain) under the member domain, and
	// [identity.ErrInvalidHandle] if that is longer than MaxLabelLen.
	MintIdentity(ctx context.Context, handle string, subdomain string) (*identity.Identity, error)
	PrivateKeyForDID(ctx context.Context, did syntax.DID) (atcrypto.PrivateKey, error)
	// KEMKeyForDID returns the private half of the identity's #atproto_kem
	// key, which keys space commit MACs (see spacecommit.KEMKeys).
	KEMKeyForDID(ctx context.Context, did syntax.DID) (*atcrypto.PrivateKeyP256, error)
	// FUTURE METHODS:
	// Updating a handle
	// UpdateHandle(ctx context.Context, did string, oldHandle string, newHandle string)
	// Rotate signing key
	// Deactivate user

	// Implements the same interface as the PLC / any identity Directory in atproto land
	identity.Directory
	db.Store[Hive]
}

type hive struct {
	// member namespace / subdomain where identities are created
	// "members.sf.club" in alice-acme.members.sf.club
	memberDomain string

	// The domain at which identity's pear is hosted at (what goes in the #atgrp) service in DID doc
	pearDomain string

	// The backing data store for hive
	store *store
}

var _ Hive = &hive{}

// toIdentity builds an identity.Identity from a stored IdentPublic and its known DID.
func idTemplateBuilder(memberDomain, pearDomain string) idTemplate {
	return func(handleInternal, opaqueID, signingPublicKey, kemPublicKey string) *identity.Identity {
		handle := syntax.Handle(handleInternal + "." + memberDomain)
		b := did.Web(opaqueID + "." + memberDomain).
			Handle(handle).
			AtprotoKey(signingPublicKey).
			Atgrp("https://" + pearDomain).
			ATProtoPDS("https://" + pearDomain)
		if kemPublicKey != "" {
			b = b.ATProtoKEMKey(kemPublicKey)
		}
		return b.Build()
	}
}

func NewHive(memberDomain string, pearDomain string, db *gorm.DB) (Hive, error) {
	template := idTemplateBuilder(memberDomain, pearDomain)
	store, err := newStore(db, template)
	if err != nil {
		return nil, err
	}
	h := &hive{
		memberDomain: memberDomain,
		pearDomain:   pearDomain,
		store:        store,
		// TODO: add a cache directory here
	}
	return h, nil
}

// Lookup implements identity.Directory
func (h *hive) Lookup(ctx context.Context, atid syntax.AtIdentifier) (*identity.Identity, error) {
	if atid.IsDID() {
		did, err := atid.AsDID()
		if err != nil {
			return nil, err
		}
		return h.LookupDID(ctx, did)
	}
	handle, err := atid.AsHandle()
	if err != nil {
		return nil, err
	}
	return h.LookupHandle(ctx, handle)
}

// LookupDID implements identity.Directory
func (h *hive) LookupDID(ctx context.Context, did syntax.DID) (*identity.Identity, error) {
	content := strings.TrimPrefix(did.String(), "did:web:")
	opaqueID, found := strings.CutSuffix(content, "."+h.memberDomain)
	if !found {
		return nil, identity.ErrDIDNotFound
	}
	return h.store.getIdentityByID(ctx, opaqueID)
}

// LookupHandle implements identity.Directory
// It strips the member domain suffix from the given handle. Handle format is <internal-handle>.<memberDomain>
// (e.g. "acmecorp2" for an org, "admin-acmecorp2" for one of its members).
func (h *hive) LookupHandle(ctx context.Context, handle syntax.Handle) (*identity.Identity, error) {
	internalHandle, found := strings.CutSuffix(handle.String(), "."+h.memberDomain)
	if !found {
		return nil, identity.ErrHandleNotFound
	}
	return h.store.getIdentityByHandle(ctx, internalHandle)
}

// Purge implements identity.Directory
func (h *hive) Purge(ctx context.Context, atid syntax.AtIdentifier) error {
	// Empty because we're not caching anything
	return nil
}

// PrivateKeyForDID implements Hive.
func (h *hive) PrivateKeyForDID(
	ctx context.Context,
	did syntax.DID,
) (atcrypto.PrivateKey, error) {
	// Validate the DID belongs to this hive and extract the opaque ID.
	content := strings.TrimPrefix(did.String(), "did:web:")
	opaqueID, after, ok := strings.Cut(content, ".")
	if !ok || after != h.memberDomain {
		return nil, identity.ErrDIDNotFound
	}
	priv, err := h.store.getSigningPrivateKeyByID(ctx, opaqueID)
	if err != nil {
		return nil, fmt.Errorf("failed to get signing private key: %w", err)
	}
	return priv, nil
}

// KEMKeyForDID implements Hive.
func (h *hive) KEMKeyForDID(
	ctx context.Context,
	did syntax.DID,
) (*atcrypto.PrivateKeyP256, error) {
	content := strings.TrimPrefix(did.String(), "did:web:")
	opaqueID, after, ok := strings.Cut(content, ".")
	if !ok || after != h.memberDomain {
		return nil, identity.ErrDIDNotFound
	}
	return h.store.getKEMPrivateKeyByID(ctx, opaqueID)
}

// MintOrgIdentity implements [Hive].
func (h *hive) MintOrgIdentity(ctx context.Context, subdomain string) (*identity.Identity, error) {
	return h.store.mintIdentity(ctx, subdomain)
}

// OrgHandleAvailable implements [Hive].
func (h *hive) OrgHandleAvailable(ctx context.Context, subdomain string) (bool, error) {
	return h.store.handleAvailable(ctx, subdomain)
}

// MintIdentity implements Hive.
func (h *hive) MintIdentity(
	ctx context.Context,
	handlePrefix string,
	subdomain string,
) (*identity.Identity, error) {
	// Ensure handle passes regex
	if !handlePattern.MatchString(handlePrefix) {
		return nil, identity.ErrInvalidHandle
	}
	label := MemberLabel(handlePrefix, subdomain)
	if len(label) > MaxLabelLen {
		return nil, identity.ErrInvalidHandle
	}
	return h.store.mintIdentity(ctx, label)
}

func (h *hive) WithTx(tx *gorm.DB) Hive {
	return &hive{
		memberDomain: h.memberDomain,
		pearDomain:   h.pearDomain,
		store:        &store{db: tx, template: h.store.template},
	}
}
