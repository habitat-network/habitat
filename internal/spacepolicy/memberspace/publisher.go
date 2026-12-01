package memberspace

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Publisher is memberspace's [spacepolicy.Hooks]. A memberspace publishes its
// policy and member list to readers as records in the authority's repo when its
// policy asks for it (0016, "Publishing to readers"). The private policy and
// member list stay the source of truth; the records are rewritten in the same
// transaction as every change to them.
type Publisher struct {
	spaces  *spaces.Store
	members *Store
}

// NewPublisher returns the hooks for memberspaces kept in store, with member
// lists in members.
func NewPublisher(store *spaces.Store, members *Store) *Publisher {
	return &Publisher{spaces: store, members: members}
}

// Apply implements [spacepolicy.Hooks]: it brings the space's published
// records in line with the policy and the member list.
func (p *Publisher) Apply(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	cfg spacepolicy.Config,
) error {
	store := p.spaces.WithTx(tx)
	policy, err := store.GetSpacePolicy(ctx, space)
	if err != nil {
		return fmt.Errorf("get policy: %w", err)
	}
	if err := spacepolicy.SyncPolicyRecord(
		ctx,
		store,
		space,
		cfg,
		policy.PublishPolicy,
	); err != nil {
		return err
	}
	var want []Entry
	if policy.PublishMembers {
		if want, err = p.members.WithTx(tx).ListMembers(ctx, space); err != nil {
			return fmt.Errorf("list members: %w", err)
		}
	}
	return p.syncMemberRecords(ctx, store, space, want)
}

// Discard implements [spacepolicy.Hooks]: it unpublishes the space's records
// and drops its member list.
func (p *Publisher) Discard(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
) error {
	store := p.spaces.WithTx(tx)
	if err := spacepolicy.DeleteRecord(
		ctx, store, space, space.SpaceAuthority(), habitat_syntax.SpacePolicyCollection, "self",
	); err != nil {
		return fmt.Errorf("unpublish policy: %w", err)
	}
	if err := p.syncMemberRecords(ctx, store, space, nil); err != nil {
		return err
	}
	if err := p.members.WithTx(tx).DeleteSpace(ctx, space); err != nil {
		return fmt.Errorf("delete members: %w", err)
	}
	return nil
}

// publishedRecords is the part of [spaces.Store] member records are published
// through.
type publishedRecords interface {
	spacepolicy.RecordWriter
	ListRecords(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		collection *syntax.NSID,
	) ([]spaces.Record, error)
}

// syncMemberRecords makes the member records published in the space exactly
// want.
func (p *Publisher) syncMemberRecords(
	ctx context.Context,
	store publishedRecords,
	space habitat_syntax.SpaceURI,
	want []Entry,
) error {
	collection := habitat_syntax.MemberspaceMemberCollection
	existing, err := store.ListRecords(ctx, space, space.SpaceAuthority(), &collection)
	if err != nil {
		return fmt.Errorf("list published members: %w", err)
	}
	wanted := make(map[string]struct{}, len(want))
	for _, entry := range want {
		wanted[entry.DID.String()] = struct{}{}
		if err := putMemberRecord(ctx, store, space, entry.DID, entry.Member); err != nil {
			return err
		}
	}
	for _, record := range existing {
		if _, keep := wanted[string(record.Rkey)]; keep {
			continue
		}
		if err := spacepolicy.DeleteRecord(
			ctx, store, space, space.SpaceAuthority(), collection, string(record.Rkey),
		); err != nil {
			return fmt.Errorf("unpublish member %s: %w", record.Rkey, err)
		}
	}
	return nil
}

// PublishMember writes did's member record if the space publishes its members,
// or removes it when member is nil.
func (p *Publisher) PublishMember(
	ctx context.Context,
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
	member *Member,
) error {
	store := p.spaces.WithTx(tx)
	policy, err := store.GetSpacePolicy(ctx, space)
	if err != nil {
		return fmt.Errorf("get policy: %w", err)
	}
	if policy.Type != spaces.PolicyMemberSpace || !policy.PublishMembers {
		return nil
	}
	if member == nil {
		return spacepolicy.DeleteRecord(
			ctx, store, space, space.SpaceAuthority(), habitat_syntax.MemberspaceMemberCollection,
			did.String(),
		)
	}
	return putMemberRecord(ctx, store, space, did, *member)
}

func putMemberRecord(
	ctx context.Context,
	store spacepolicy.RecordWriter,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
	member Member,
) error {
	value, err := spaces.MarshalRecord(comatproto.ComAtprotoMemberspaceMember{
		Read: member.Read, Write: member.Write,
	})
	if err != nil {
		return fmt.Errorf("marshal member record: %w", err)
	}
	_, _, err = store.PutRecord(
		ctx, space, space.SpaceAuthority(), habitat_syntax.MemberspaceMemberCollection,
		syntax.RecordKey(did.String()), value,
	)
	if err != nil {
		return fmt.Errorf("publish member %s: %w", did, err)
	}
	return nil
}
