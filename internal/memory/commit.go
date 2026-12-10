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
// [ErrCommitInProgress]; a commit that failed can be retried at once and
// finishes into the same space and record.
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

	err = s.kv.PutIfAbsent(ctx, lockKey(id), struct{}{}, lockTTL)
	if errors.Is(err, keyval.ErrAlreadyExists) {
		return "", ErrCommitInProgress
	} else if err != nil {
		return "", fmt.Errorf("lock memory stage: %w", err)
	}
	// Released on failure too, so the commit can be retried at once. A lock
	// that fails to delete expires after lockTTL.
	defer func() { _ = s.kv.Delete(context.WithoutCancel(ctx), lockKey(id)) }()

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
	if _, err := s.relations.SetUserRelation(
		ctx, draft.Creator, space, habitat_syntax.SpaceRoleManager,
	); err != nil {
		return "", fmt.Errorf("grant creator memory space: %w", err)
	}
	for _, reader := range readers {
		if _, err := s.relations.SetUserRelation(
			ctx, reader, space, habitat_syntax.SpaceRoleReader,
		); err != nil {
			return "", fmt.Errorf("grant member memory space: %w", err)
		}
	}
	return space, nil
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
