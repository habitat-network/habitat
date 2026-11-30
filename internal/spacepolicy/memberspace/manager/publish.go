package manager

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// A memberspace publishes its policy and member list to readers as records in
// the authority's repo when its policy asks for it (0016, "Publishing to
// readers"). The private policy and member list stay the source of truth; these
// records are rewritten in the same transaction as every change to them.

// Republish brings the space's published records in line with its policy and
// member list. Call it after the policy changes.
func (m *Manager) Republish(ctx context.Context, uri habitat_syntax.SpaceURI) error {
	return m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return m.republish(ctx, tx, uri)
	})
}

func (m *Manager) republish(ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI) error {
	store := m.spaces.WithTx(tx)
	policy, err := store.GetSpacePolicy(ctx, uri)
	if err != nil {
		return fmt.Errorf("get policy: %w", err)
	}
	isMemberspace := policy.Type == spaces.PolicyMemberSpace
	authority := uri.SpaceAuthority()

	if isMemberspace && policy.PublishPolicy {
		value, err := spaces.MarshalRecord(comatproto.ComAtprotoSpacePolicy{Policy: policy})
		if err != nil {
			return fmt.Errorf("marshal policy record: %w", err)
		}
		_, _, err = store.PutRecord(
			ctx, uri, authority, habitat_syntax.SpacePolicyCollection, "self", value,
		)
		if err != nil {
			return fmt.Errorf("publish policy: %w", err)
		}
	} else if err := deleteRecord(
		ctx, store, uri, authority, habitat_syntax.SpacePolicyCollection, "self",
	); err != nil {
		return fmt.Errorf("unpublish policy: %w", err)
	}

	collection := habitat_syntax.MemberspaceMemberCollection
	existing, err := store.ListRecords(ctx, uri, authority, &collection)
	if err != nil {
		return fmt.Errorf("list published members: %w", err)
	}
	var want []memberspace.Entry
	if isMemberspace && policy.PublishMembers {
		if want, err = m.members.WithTx(tx).ListMembers(ctx, uri); err != nil {
			return fmt.Errorf("list members: %w", err)
		}
	}
	wanted := make(map[string]struct{}, len(want))
	for _, entry := range want {
		wanted[entry.DID.String()] = struct{}{}
		if err := m.putMemberRecord(ctx, store, uri, entry.DID, entry.Member); err != nil {
			return err
		}
	}
	for _, record := range existing {
		if _, keep := wanted[string(record.Rkey)]; keep {
			continue
		}
		if err := deleteRecord(
			ctx,
			store,
			uri,
			authority,
			collection,
			string(record.Rkey),
		); err != nil {
			return fmt.Errorf("unpublish member %s: %w", record.Rkey, err)
		}
	}
	return nil
}

// publishMember writes did's member record if the space publishes its members,
// or removes it when member is nil.
func (m *Manager) publishMember(
	ctx context.Context,
	tx *gorm.DB,
	uri habitat_syntax.SpaceURI,
	did syntax.DID,
	member *memberspace.Member,
) error {
	store := m.spaces.WithTx(tx)
	policy, err := store.GetSpacePolicy(ctx, uri)
	if err != nil {
		return fmt.Errorf("get policy: %w", err)
	}
	if policy.Type != spaces.PolicyMemberSpace || !policy.PublishMembers {
		return nil
	}
	if member == nil {
		return deleteRecord(
			ctx, store, uri, uri.SpaceAuthority(), habitat_syntax.MemberspaceMemberCollection,
			did.String(),
		)
	}
	return m.putMemberRecord(ctx, store, uri, did, *member)
}

func (m *Manager) putMemberRecord(
	ctx context.Context,
	store spaces.Store,
	uri habitat_syntax.SpaceURI,
	did syntax.DID,
	member memberspace.Member,
) error {
	value, err := spaces.MarshalRecord(comatproto.ComAtprotoMemberspaceMember{
		Read: member.Read, Write: member.Write,
	})
	if err != nil {
		return fmt.Errorf("marshal member record: %w", err)
	}
	_, _, err = store.PutRecord(
		ctx, uri, uri.SpaceAuthority(), habitat_syntax.MemberspaceMemberCollection,
		syntax.RecordKey(did.String()), value,
	)
	if err != nil {
		return fmt.Errorf("publish member %s: %w", did, err)
	}
	return nil
}

// deleteRecord deletes a record, treating one that isn't there as deleted.
func deleteRecord(
	ctx context.Context,
	store spaces.Store,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey string,
) error {
	err := store.DeleteRecord(ctx, uri, repo, collection, rkey)
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return nil
	}
	return err
}
