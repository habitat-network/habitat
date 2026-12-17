package spaceevents

import (
	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// The events' JSON is stored in job rows, and a job may be worked by a later
// release of pear than the one that inserted it: add fields, never rename or
// repurpose one.

// RecordRef names a record within the repo of the event that carries it.
type RecordRef struct {
	Collection syntax.NSID
	Rkey       syntax.RecordKey
}

// SpaceCreated reports a new space.
type SpaceCreated struct {
	Space habitat_syntax.SpaceURI `json:"space"`
}

// PolicyChanged reports that a space's policy was replaced.
type PolicyChanged struct {
	Space habitat_syntax.SpaceURI `json:"space"`
}

// SpaceDeleted reports that a space and everything in it was deleted.
type SpaceDeleted struct {
	Space habitat_syntax.SpaceURI `json:"space"`
}

// RecordsWritten reports one revision of a repo kept on this server: a batch
// of record writes that changed something.
type RecordsWritten struct {
	Space habitat_syntax.SpaceURI `json:"space"`
	Repo  syntax.DID              `json:"repo"`
	// Rev and Hash are the repo's head after the write.
	Rev  syntax.TID `json:"rev"`
	Hash []byte     `json:"hash"`
	// SpaceRev is the space's revision after the write and PrevSpaceRev its
	// revision before it. Both are empty when AuthorityElsewhere.
	SpaceRev     syntax.TID `json:"spaceRev,omitempty"`
	PrevSpaceRev syntax.TID `json:"prevSpaceRev,omitempty"`
	// AuthorityElsewhere says the space's authority is hosted on another
	// server: this server keeps the repo but not the space.
	AuthorityElsewhere bool `json:"authorityElsewhere,omitempty"`
	// Records are the records the batch changed. Only synchronous listeners
	// see them: they are not stored with the event.
	Records []RecordRef `json:"-"`
}

// RemoteWriteReported reports that the server of an external writer, whose
// repo is kept there, announced the repo's head in a space hosted here, or
// that such a writer arrived with a space migrated here.
type RemoteWriteReported struct {
	Space habitat_syntax.SpaceURI `json:"space"`
	Repo  syntax.DID              `json:"repo"`
	// Rev and Hash are the head the writer's server reported.
	Rev  syntax.TID `json:"rev"`
	Hash []byte     `json:"hash"`
	// Advanced says the report moved the writer's head in the space, at
	// SpaceRev (after PrevSpaceRev). It is false for a report at or behind
	// the head already known and for a writer imported with its space: those
	// change nothing a syncer follows, but the writer's records may still
	// need fetching.
	Advanced     bool       `json:"advanced,omitempty"`
	SpaceRev     syntax.TID `json:"spaceRev,omitempty"`
	PrevSpaceRev syntax.TID `json:"prevSpaceRev,omitempty"`
}

// RemoteRecordsSynced reports that records fetched from an external writer
// were stored, up to Rev of the writer's repo.
type RemoteRecordsSynced struct {
	Space habitat_syntax.SpaceURI `json:"space"`
	Repo  syntax.DID              `json:"repo"`
	Rev   syntax.TID              `json:"rev"`
}

// WriterRemoved reports that a repo left a space's writer set, at SpaceRev
// (after PrevSpaceRev).
type WriterRemoved struct {
	Space        habitat_syntax.SpaceURI `json:"space"`
	Repo         syntax.DID              `json:"repo"`
	SpaceRev     syntax.TID              `json:"spaceRev"`
	PrevSpaceRev syntax.TID              `json:"prevSpaceRev"`
}

// AccessChanged reports that who may reach a space changed.
type AccessChanged struct {
	Space habitat_syntax.SpaceURI `json:"space"`
}
