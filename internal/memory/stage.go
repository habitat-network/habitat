package memory

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/keyval"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// stageEntry is a stage as kept in keyval. The space key and rkey are fixed
// when the draft is staged, so every commit of it with the same audience,
// retried or concurrent, writes the same space and record.
type stageEntry struct {
	State    State                         `json:"state"`
	Draft    Draft                         `json:"draft"`
	SpaceKey habitat_syntax.SpaceKey       `json:"spaceKey"`
	Rkey     syntax.RecordKey              `json:"rkey"`
	URI      habitat_syntax.SpaceRecordURI `json:"uri,omitempty"`
	// Target is the space a commit last tried to write the record into. It
	// is saved before the write, so a retry with an audience in another
	// space deletes that record first.
	Target habitat_syntax.SpaceURI `json:"target,omitempty"`
}

func (e stageEntry) status() Status {
	return Status{State: e.State, Draft: e.Draft, URI: e.URI}
}

var stageIDEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// newStageID returns 128 random bits as lowercase unpadded base32.
func newStageID() StageID {
	var b [16]byte
	// crypto/rand.Read never returns an error.
	_, _ = rand.Read(b[:])
	return StageID(strings.ToLower(stageIDEncoding.EncodeToString(b[:])))
}

func stageKey(id StageID) string { return "stage:" + string(id) }
func lockKey(id StageID) string  { return "lock:" + string(id) }

func validateDraft(d Draft) error {
	switch {
	case strings.TrimSpace(d.Content) == "":
		return fmt.Errorf("%w: content is empty", ErrInvalidDraft)
	case len(d.Content) > MaxContentBytes:
		return fmt.Errorf("%w: content is over %d bytes", ErrInvalidDraft, MaxContentBytes)
	case utf8.RuneCountInString(d.Title) > MaxTitleRunes:
		return fmt.Errorf("%w: title is over %d characters", ErrInvalidDraft, MaxTitleRunes)
	}
	return nil
}

// Stage validates d, checks its creator is a member of its org, and keeps it
// for [StageTTL] awaiting [Service.Commit].
func (s *Service) Stage(ctx context.Context, d Draft) (StageID, error) {
	if err := validateDraft(d); err != nil {
		return "", err
	}
	if err := s.checkMember(ctx, d.Org, d.Creator); err != nil {
		return "", err
	}
	id := newStageID()
	entry := stageEntry{
		State:    StatePending,
		Draft:    d,
		SpaceKey: habitat_syntax.SpaceKey(syntax.NewTIDNow(0)),
		Rkey:     syntax.RecordKey(syntax.NewTIDNow(0)),
	}
	if err := s.kv.PutIfAbsent(ctx, stageKey(id), entry, StageTTL); err != nil {
		return "", fmt.Errorf("stage memory: %w", err)
	}
	return id, nil
}

// Status returns the stage id to its creator, actor.
func (s *Service) Status(ctx context.Context, id StageID, actor syntax.DID) (Status, error) {
	entry, err := s.load(ctx, id, actor)
	if err != nil {
		return Status{}, err
	}
	return entry.status(), nil
}

// Discard drops the pending stage id for its creator, actor. Discarding a
// committed stage does nothing: the memory stays saved. While a commit of id
// runs it returns [ErrCommitInProgress].
func (s *Service) Discard(ctx context.Context, id StageID, actor syntax.DID) error {
	entry, err := s.load(ctx, id, actor)
	if err != nil {
		return err
	}
	if entry.State == StateCommitted {
		return nil
	}
	unlock, err := s.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	// A commit may have finished between the first read and the lock.
	entry, err = s.load(ctx, id, actor)
	if err != nil {
		return err
	}
	if entry.State == StateCommitted {
		return nil
	}
	err = s.kv.Delete(ctx, stageKey(id))
	if errors.Is(err, keyval.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("discard memory: %w", err)
	}
	return nil
}

// load reads the stage id, which only its creator, actor, may see.
func (s *Service) load(ctx context.Context, id StageID, actor syntax.DID) (stageEntry, error) {
	var entry stageEntry
	err := s.kv.Get(ctx, stageKey(id), &entry)
	if errors.Is(err, keyval.ErrNotFound) {
		return stageEntry{}, ErrNotFound
	} else if err != nil {
		return stageEntry{}, fmt.Errorf("load memory stage: %w", err)
	}
	if entry.Draft.Creator != actor {
		return stageEntry{}, ErrNotCreator
	}
	return entry, nil
}

func (s *Service) checkMember(ctx context.Context, org, did syntax.DID) error {
	member, err := s.groups.IsMember(ctx, org, did)
	if err != nil {
		return fmt.Errorf("check org membership: %w", err)
	}
	if !member {
		return fmt.Errorf("%w: %s", ErrNotMember, did)
	}
	return nil
}
