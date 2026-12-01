package spacepolicy

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Policies with a publishPolicy flag publish the policy object as a
// com.atproto.space.policy/self record in the authority's repo (0016,
// "Publishing to readers"). The stored policy stays the source of truth.

// RecordDeleter deletes records. [spaces.Store] implements it.
type RecordDeleter interface {
	DeleteRecord(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		collection syntax.NSID,
		rkey string,
	) error
}

// RecordWriter puts and deletes records. [spaces.Store] implements it.
type RecordWriter interface {
	RecordDeleter
	PutRecord(
		ctx context.Context,
		space habitat_syntax.SpaceString,
		repo syntax.DID,
		collection syntax.NSID,
		rkey syntax.RecordKey,
		value spaces.MarshaledRecord,
	) (habitat_syntax.SpaceRecordURI, *cid.Cid, error)
}

// SyncPolicyRecord publishes cfg as the space's policy record if publish is
// set, and removes the record otherwise.
func SyncPolicyRecord(
	ctx context.Context,
	store RecordWriter,
	space habitat_syntax.SpaceURI,
	cfg Config,
	publish bool,
) error {
	if !publish {
		return DeleteRecord(
			ctx, store, space, space.SpaceAuthority(), habitat_syntax.SpacePolicyCollection, "self")
	}
	value, err := spaces.MarshalRecord(comatproto.ComAtprotoSpacePolicy{Policy: cfg})
	if err != nil {
		return fmt.Errorf("marshal policy record: %w", err)
	}
	_, _, err = store.PutRecord(
		ctx, space, space.SpaceAuthority(), habitat_syntax.SpacePolicyCollection, "self", value,
	)
	if err != nil {
		return fmt.Errorf("publish policy: %w", err)
	}
	return nil
}

// DeleteRecord deletes a record, treating one that isn't there as deleted.
func DeleteRecord(
	ctx context.Context,
	store RecordDeleter,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey string,
) error {
	err := store.DeleteRecord(ctx, space, repo, collection, rkey)
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return nil
	}
	return err
}
