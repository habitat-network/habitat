package bridge

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Principal kinds.
const (
	PrincipalEmail   = "email"
	PrincipalAccount = "account"
)

// Principal is who a source ACL names: an email, or an account in a source.
type Principal struct {
	// Kind is PrincipalEmail or PrincipalAccount.
	Kind string
	// Source is the source an account belongs to; empty for an email.
	Source string
	Value  string
}

// String returns the principal as "<kind>:<value>", or
// "<kind>:<source>:<value>" when it names a source.
func (p Principal) String() string {
	if p.Source == "" {
		return p.Kind + ":" + p.Value
	}
	return p.Kind + ":" + p.Source + ":" + p.Value
}

// Resolver maps a principal to the DID of the account it names in group's
// world, if any. It says nothing about membership: the kit checks that.
type Resolver interface {
	Resolve(ctx context.Context, group syntax.DID, p Principal) (syntax.DID, bool, error)
}

// Member is a person who was, when resolved, a member of the connection's
// group. Grant calls take a Member and never a raw DID, so a connector cannot
// grant a bridged space to someone outside the group. The only way to get one
// is [KitIdentity.Resolve].
type Member struct{ did syntax.DID }

// DID returns the member's account.
func (m Member) DID() syntax.DID { return m.did }

// KitIdentity maps a source's principals to the group's members.
type KitIdentity struct{ k *Kit }

// Identity returns the kit's identity part.
func (k *Kit) Identity() *KitIdentity { return &KitIdentity{k: k} }

// Resolve returns the member p names. It is false for a principal that does
// not resolve, and for one that resolves to someone who is not a current
// member of the group: the connector must treat both as "nobody to grant".
//
// Resolving may write: the link resolver mints an identity for an email at
// the group's domain and writes the group's [MethodDomain] link of it. So
// every call, a link hit included, first checks the fence, in a transaction
// of its own, and a fenced kit gets [ErrFenced] and resolves, mints and
// writes nothing. The check and the link write are not one transaction (the
// [LinkStore] owns the write's), so a job fenced between the two can still
// write one link; the link is the group's evidence, true whoever writes it.
func (i *KitIdentity) Resolve(ctx context.Context, p Principal) (Member, bool, error) {
	k := i.k
	if k.deps.Resolver == nil {
		return Member{}, false, nil
	}
	if err := k.checkFence(ctx); err != nil {
		return Member{}, false, err
	}
	did, ok, err := k.deps.Resolver.Resolve(ctx, k.conn.Group, p)
	if err != nil || !ok {
		return Member{}, false, err
	}
	member, err := k.deps.Groups.IsMember(ctx, k.conn.Group, did)
	if err != nil {
		return Member{}, false, fmt.Errorf("check group membership: %w", err)
	}
	if !member {
		return Member{}, false, nil
	}
	return Member{did: did}, true, nil
}

// ResolveAny tries each principal in order, as [KitIdentity.Resolve] does,
// fence check included, and returns the first member one of them names, with
// the principal that named it. It is false when none names a current member.
func (i *KitIdentity) ResolveAny(
	ctx context.Context, ps ...Principal,
) (Member, Principal, bool, error) {
	for _, p := range ps {
		m, ok, err := i.Resolve(ctx, p)
		if err != nil {
			return Member{}, Principal{}, false, err
		}
		if ok {
			return m, p, true, nil
		}
	}
	return Member{}, Principal{}, false, nil
}

// Watch records that the connection wants to hear about changes to p, under
// tag. Watching twice is a no-op. A watch is keyed by p's normalized form
// ([NormalizePrincipal]): watching an email in any case watches the one
// email, and [IdentityChange.Principal] is always the normalized form, not
// the spelling watched. It refuses, writing nothing, a principal that does
// not normalize ([ErrInvalidPrincipal]). [KitIdentity.Resolve] reports such
// a principal as nobody, without an error, so a connector watching the
// principals it could not resolve must first skip those that do not
// normalize (see [AccessSyncer]): a malformed one would fail its sync.
func (i *KitIdentity) Watch(ctx context.Context, p Principal, tag string) error {
	k := i.k
	p, err := NormalizePrincipal(p)
	if err != nil {
		return err
	}
	return k.write(ctx, func(tx *gorm.DB) error {
		return tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&Watch{Connection: k.conn.ID, Principal: p.String(), Tag: tag}).Error
	})
}

// Unwatch undoes [KitIdentity.Watch], for p in any spelling that normalizes
// to the one watched. Not watching is a no-op; a principal that does not
// normalize is refused ([ErrInvalidPrincipal]).
func (i *KitIdentity) Unwatch(ctx context.Context, p Principal, tag string) error {
	k := i.k
	p, err := NormalizePrincipal(p)
	if err != nil {
		return err
	}
	return k.write(ctx, func(tx *gorm.DB) error {
		return tx.Where("connection = ? AND principal = ? AND tag = ?",
			k.conn.ID, p.String(), tag).Delete(&Watch{}).Error
	})
}
