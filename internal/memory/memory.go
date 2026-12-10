// Package memory saves memories: short notes a member asks an assistant to
// remember for their org. A memory is first staged as a draft, while the member
// chooses who can read it, and then committed as a network.habitat.memory.note
// record in the creator's repo, in a space the org owns.
//
// The service is trusted: callers authenticate the actor, and the service
// checks the actor is the draft's creator and a member of its org.
package memory

import (
	"context"
	"errors"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"

	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	// SpaceType is the type of every space holding memories.
	SpaceType syntax.NSID = "network.habitat.memory.space"
	// NoteCollection is the collection of memory records.
	NoteCollection syntax.NSID = "network.habitat.memory.note"
	// selfKey is the key of the org's shared memory space.
	selfKey habitat_syntax.SpaceKey = "self"
)

const (
	// StageTTL is how long a draft, or the marker of a committed draft, is
	// kept.
	StageTTL = 15 * time.Minute
	// MaxContentBytes is the largest memory content accepted, in bytes.
	MaxContentBytes = 32 << 10
	// MaxTitleRunes is the longest memory title accepted, in runes.
	MaxTitleRunes = 200
	// MaxMembers is the most people a memory can be shared with.
	MaxMembers = 50
)

var (
	// ErrNotFound is returned for a stage that was never made, has expired,
	// or was discarded.
	ErrNotFound = errors.New("memory: stage not found")
	// ErrNotCreator is returned when the actor did not stage the draft.
	ErrNotCreator = errors.New("memory: not the creator of this memory")
	// ErrNotMember is returned when the creator, or someone the memory is
	// shared with, is not a member of the org.
	ErrNotMember = errors.New("memory: not a member of the org")
	// ErrNoMembers is returned for a specific-people audience with nobody in
	// it besides the creator.
	ErrNoMembers = errors.New("memory: no members chosen")
	// ErrTooManyMembers is returned for a specific-people audience of more
	// than MaxMembers people.
	ErrTooManyMembers = errors.New("memory: too many members chosen")
	// ErrCommitInProgress is returned while another commit of the same stage
	// is running.
	ErrCommitInProgress = errors.New("memory: commit in progress")
	// ErrInvalidDraft is returned for a draft with no content, or content or
	// a title over the limits.
	ErrInvalidDraft = errors.New("memory: invalid draft")
)

// StageID identifies a staged draft. It travels in share-page URLs.
type StageID string

// Draft is a memory before it is saved.
type Draft struct {
	Org     syntax.DID `json:"org"`
	Creator syntax.DID `json:"creator"`
	Title   string     `json:"title,omitempty"`
	Content string     `json:"content,omitempty"`
	// Client names the assistant that drafted the memory.
	Client string `json:"client,omitempty"`
}

// Audience is who can read a memory: [Everyone], [Private] or [Members].
type Audience interface{ isAudience() }

// Everyone shares the memory with every member of the org.
type Everyone struct{}

// Private keeps the memory to its creator.
type Private struct{}

// Members shares the memory with the creator and the chosen members.
type Members struct{ DIDs []syntax.DID }

func (Everyone) isAudience() {}
func (Private) isAudience()  {}
func (Members) isAudience()  {}

// State is where a stage is in its life.
type State int

const (
	// StatePending is a draft waiting for an audience.
	StatePending State = iota
	// StateCommitted is a draft that was saved.
	StateCommitted
)

// Status is a stage as its creator sees it. A committed stage's draft has no
// content, and its URI is the saved record's.
type Status struct {
	State State
	Draft Draft
	URI   habitat_syntax.SpaceRecordURI
}

// Groups is the org membership and group-space surface the service uses.
type Groups interface {
	IsMember(ctx context.Context, group, actor syntax.DID) (bool, error)
	CreateSpace(
		ctx context.Context,
		group syntax.DID,
		spaceType syntax.NSID,
		skey habitat_syntax.SpaceKey,
		policy spaces.Policy,
	) (habitat_syntax.SpaceURI, error)
}

// Lifecycle creates the per-memory spaces.
type Lifecycle interface {
	Create(
		ctx context.Context,
		authority syntax.DID,
		spaceType syntax.NSID,
		skey habitat_syntax.SpaceKey,
		policy spaces.Policy,
	) (habitat_syntax.SpaceURI, error)
}

// Relations grants and revokes roles in the per-memory spaces.
type Relations interface {
	SetUserRelation(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) (habitat_syntax.SpaceRecordURI, error)
	// ListUserSubjects lists the users holding role on space, directly or
	// through a role that implies it.
	ListUserSubjects(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) ([]syntax.DID, error)
	// RevokeUser removes every role did holds directly on space.
	RevokeUser(ctx context.Context, did syntax.DID, space habitat_syntax.SpaceURI) error
}

// Records writes the memory record, and deletes one written to a space the
// final audience does not use.
type Records interface {
	PutRecord(
		ctx context.Context,
		space habitat_syntax.SpaceString,
		repo syntax.DID,
		collection syntax.NSID,
		rkey syntax.RecordKey,
		value spaces.MarshaledRecord,
	) (habitat_syntax.SpaceRecordURI, *cid.Cid, error)
	// DeleteRecord deletes a record; one that doesn't exist, or whose space
	// doesn't, is not an error.
	DeleteRecord(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		collection syntax.NSID,
		rkey string,
	) error
}

// Service stages and commits memories.
type Service struct {
	kv        keyval.Store
	groups    Groups
	lifecycle Lifecycle
	relations Relations
	records   Records
	now       func() time.Time
}

// New returns a Service that stages drafts in kv, which should be namespaced
// to it, and saves them through groups, lifecycle, relations and records. now
// stamps each memory's createdAt.
func New(
	kv keyval.Store,
	groups Groups,
	lifecycle Lifecycle,
	relations Relations,
	records Records,
	now func() time.Time,
) *Service {
	return &Service{
		kv:        kv,
		groups:    groups,
		lifecycle: lifecycle,
		relations: relations,
		records:   records,
		now:       now,
	}
}

// SelfSpace is org's shared memory space, readable and writable by every
// member.
func SelfSpace(org syntax.DID) habitat_syntax.SpaceURI {
	return habitat_syntax.ConstructSpaceURI(org, SpaceType, selfKey)
}
