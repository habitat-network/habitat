package memory

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// lockTTL bounds how long a crashed commit holds its stage's lock.
const lockTTL = time.Minute

// Commit saves the stage id for its creator, actor, readable by audience a,
// and returns the record's URI. Committing a committed stage returns the same
// URI without writing again. While another commit of id runs it returns
// [ErrCommitInProgress]; a commit that failed can be retried at once, and
// with the same audience finishes into the same space and record. A retry
// with an audience in another space (the org's shared space or the memory's
// own) first deletes any record the failed commit wrote, so the memory is
// only ever left readable by the audience it was finally saved with.
func (s *Service) Commit(
	ctx context.Context,
	id StageID,
	actor syntax.DID,
	a Audience,
) (habitat_syntax.SpaceRecordURI, error) {
	entry, err := s.load(ctx, id, actor)
	if err != nil {
		return "", err
	}
	if entry.State == StateCommitted {
		return entry.URI, nil
	}

	unlock, err := s.lock(ctx, id)
	if err != nil {
		return "", err
	}
	defer unlock()

	// A commit that held the lock may have finished since the first read.
	entry, err = s.load(ctx, id, actor)
	if err != nil {
		return "", err
	}
	if entry.State == StateCommitted {
		return entry.URI, nil
	}

	draft := entry.Draft
	if err := s.checkMember(ctx, draft.Org, draft.Creator); err != nil {
		return "", err
	}
	space, err := s.createSpace(ctx, entry, a)
	if err != nil {
		return "", err
	}
	if err := s.retarget(ctx, id, &entry, space); err != nil {
		return "", err
	}
	uri, err := s.putNote(ctx, space, entry)
	if err != nil {
		return "", err
	}

	entry.State = StateCommitted
	entry.URI = uri
	entry.Draft.Content = ""
	if err := s.kv.Put(ctx, stageKey(id), entry, StageTTL); err != nil {
		return "", fmt.Errorf("mark memory committed: %w", err)
	}
	return uri, nil
}

// retarget saves space as the stage's target before its record is written
// there. A record an earlier attempt may have written to another space is
// deleted first; the old target is kept until then, so a failed delete is
// retried by the next commit.
func (s *Service) retarget(
	ctx context.Context,
	id StageID,
	entry *stageEntry,
	space habitat_syntax.SpaceURI,
) error {
	if entry.Target == space {
		return nil
	}
	if entry.Target != "" {
		if err := s.records.DeleteRecord(ctx, entry.Target, entry.Draft.Creator,
			NoteCollection, entry.Rkey.String()); err != nil {
			return fmt.Errorf("delete memory from earlier space: %w", err)
		}
	}
	entry.Target = space
	if err := s.kv.Put(ctx, stageKey(id), *entry, StageTTL); err != nil {
		return fmt.Errorf("save memory target: %w", err)
	}
	return nil
}

// lock takes the stage's lock, which a commit or discard of id holds while it
// changes the stage, and returns its release. The release runs on failure
// too, so the operation can be retried at once; a lock that fails to delete
// expires after lockTTL.
func (s *Service) lock(ctx context.Context, id StageID) (func(), error) {
	err := s.kv.PutIfAbsent(ctx, lockKey(id), struct{}{}, lockTTL)
	if errors.Is(err, keyval.ErrAlreadyExists) {
		return nil, ErrCommitInProgress
	} else if err != nil {
		return nil, fmt.Errorf("lock memory stage: %w", err)
	}
	return func() { _ = s.kv.Delete(context.WithoutCancel(ctx), lockKey(id)) }, nil
}

// createSpace creates the space for audience a, or finds it already created
// by an earlier attempt, and grants the per-memory roles.
func (s *Service) createSpace(
	ctx context.Context,
	entry stageEntry,
	a Audience,
) (habitat_syntax.SpaceURI, error) {
	draft := entry.Draft
	var readers []syntax.DID
	switch a := a.(type) {
	case Everyone:
		err := ignoreExists(s.groups.CreateSpace(ctx, draft.Org, SpaceType, selfKey, spaces.Policy{
			Type: spaces.PolicyAtgrp,
			Grants: []spaces.AtgrpGrant{
				{Role: atgrp.MemberRole, Read: true, Write: true},
			},
		}))
		if err != nil {
			return "", fmt.Errorf("create shared memory space: %w", err)
		}
		return SelfSpace(draft.Org), nil
	case Private:
	case Members:
		var err error
		readers, err = s.readers(ctx, draft, a.DIDs)
		if err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unknown memory audience %T", a)
	}

	space := habitat_syntax.ConstructSpaceURI(draft.Org, SpaceType, entry.SpaceKey)
	err := ignoreExists(s.lifecycle.Create(ctx, draft.Org, SpaceType, entry.SpaceKey,
		spaces.Policy{Type: spaces.PolicyRelationSpace}))
	if err != nil {
		return "", fmt.Errorf("create memory space: %w", err)
	}
	if err := s.setAudience(ctx, space, draft.Creator, readers); err != nil {
		return "", err
	}
	return space, nil
}

// setAudience makes creator the manager of space and readers its only other
// users. An earlier attempt at the same stage may have granted a wider
// audience to the same space; those grants are revoked, so a retry with
// fewer people never leaves the dropped ones able to read the memory.
func (s *Service) setAudience(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	creator syntax.DID,
	readers []syntax.DID,
) error {
	keep := map[syntax.DID]bool{
		// The org owns the space; its ownership is not a grant to revoke.
		space.SpaceAuthority(): true,
		creator:                true,
	}
	for _, did := range readers {
		keep[did] = true
	}
	// Every role implies reader, so this lists every user of the space.
	present, err := s.relations.ListUserSubjects(ctx, space, habitat_syntax.SpaceRoleReader)
	if err != nil {
		return fmt.Errorf("list memory space users: %w", err)
	}
	for _, did := range present {
		if keep[did] {
			continue
		}
		if err := s.relations.RevokeUser(ctx, did, space); err != nil {
			return fmt.Errorf("revoke memory space user: %w", err)
		}
	}
	if _, err := s.relations.SetUserRelation(
		ctx, creator, space, habitat_syntax.SpaceRoleManager,
	); err != nil {
		return fmt.Errorf("grant creator memory space: %w", err)
	}
	for _, did := range readers {
		if _, err := s.relations.SetUserRelation(
			ctx, did, space, habitat_syntax.SpaceRoleReader,
		); err != nil {
			return fmt.Errorf("grant member memory space: %w", err)
		}
	}
	return nil
}

// readers normalizes a specific-people audience: the creator and duplicates
// are dropped, and everyone left must be a member of the org.
func (s *Service) readers(
	ctx context.Context,
	draft Draft,
	dids []syntax.DID,
) ([]syntax.DID, error) {
	seen := map[syntax.DID]bool{draft.Creator: true}
	readers := make([]syntax.DID, 0, len(dids))
	for _, did := range dids {
		if seen[did] {
			continue
		}
		seen[did] = true
		readers = append(readers, did)
	}
	if len(readers) == 0 {
		return nil, ErrNoMembers
	}
	if len(readers) > MaxMembers {
		return nil, fmt.Errorf("%w: at most %d", ErrTooManyMembers, MaxMembers)
	}
	for _, did := range readers {
		if err := s.checkMember(ctx, draft.Org, did); err != nil {
			return nil, err
		}
	}
	return readers, nil
}

// ignoreExists drops a space-creation result, treating a space that already
// exists as created.
func ignoreExists(_ habitat_syntax.SpaceURI, err error) error {
	if errors.Is(err, spaces.ErrSpaceAlreadyExists) ||
		errors.Is(err, spacepolicy.ErrSpaceAlreadyExists) {
		return nil
	}
	return err
}

// putNote writes the memory record into the creator's repo in space, under
// the stage's rkey.
func (s *Service) putNote(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	entry stageEntry,
) (habitat_syntax.SpaceRecordURI, error) {
	draft := entry.Draft
	value, err := spaces.MarshalRecord(habitat.NetworkHabitatMemoryNote{
		Content:   draft.Content,
		Title:     draft.Title,
		CreatedBy: draft.Creator.String(),
		CreatedAt: s.now().UTC().Format(syntax.AtprotoDatetimeLayout),
		Client:    draft.Client,
	})
	if err != nil {
		return "", fmt.Errorf("encode memory: %w", err)
	}
	uri, _, err := s.records.PutRecord(ctx, space, draft.Creator, NoteCollection, entry.Rkey, value)
	if err != nil {
		return "", fmt.Errorf("write memory: %w", err)
	}
	return uri, nil
}
