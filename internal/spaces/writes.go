package spaces

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spacecommit"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// WriteAction is the kind of operation a [Write] performs.
type WriteAction string

const (
	WriteCreate WriteAction = "create"
	WriteUpdate WriteAction = "update"
	WriteDelete WriteAction = "delete"
	// WritePut creates the record, or updates it if it exists. Which one is
	// decided inside the batch's transaction, against the record as the
	// writes before it in the batch left it, so a put never races another
	// writer the way reading first and then choosing would.
	WritePut WriteAction = "put"
)

// Write is a single operation in an [Store.ApplyWrites] batch. Rkey may be
// empty only for WriteCreate and WritePut, in which case one is generated (and
// a put creates). Value is unused by WriteDelete.
type Write struct {
	Action     WriteAction
	Collection syntax.NSID
	Rkey       syntax.RecordKey
	Value      MarshaledRecord
	// SwapCID, if set, requires the current record to have this CID.
	SwapCID string
}

// WriteResult is the outcome of one [Write]. Cid is nil for WriteDelete.
type WriteResult struct {
	URI habitat_syntax.SpaceRecordURI
	Cid *cid.Cid
}

// PutRecord creates or replaces one record, as a [WritePut] batch of
// [Store.ApplyWrites]; an empty rkey gets a generated TID. It takes the
// record value as a [MarshaledRecord] — callers must validate and marshal
// user input via [MarshalRecord] before calling PutRecord.
func (s *Store) PutRecord(
	ctx context.Context,
	spaceRef habitat_syntax.SpaceString,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	value MarshaledRecord,
) (habitat_syntax.SpaceRecordURI, *cid.Cid, error) {
	space := habitat_syntax.ConstructSpaceURI(
		spaceRef.SpaceAuthority(), spaceRef.SpaceType(), spaceRef.SpaceKey())
	results, err := s.applyWrites(ctx, "spaces.PutRecord", space, repo, batch(Write{
		Action: WritePut, Collection: collection, Rkey: rkey, Value: value,
	}))
	if err != nil {
		return "", nil, err
	}
	return results[0].URI, results[0].Cid, nil
}

// DeleteRecord deletes one record, as a [WriteDelete] batch of
// [Store.ApplyWrites], except that a record or space that doesn't exist is
// not an error: there is nothing to delete.
func (s *Store) DeleteRecord(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey string,
) error {
	_, err := s.applyWrites(ctx, "spaces.DeleteRecord", uri, repo, batch(Write{
		Action: WriteDelete, Collection: collection, Rkey: syntax.RecordKey(rkey),
	}))
	if errors.Is(err, ErrRecordNotFound) || errors.Is(err, ErrSpaceNotFound) {
		return nil
	}
	return err
}

// ApplyWrites applies a batch of creates, updates, puts and deletes to a
// repo atomically: either every write lands or none does. results is
// parallel to writes. A create of an existing record fails with
// [ErrRecordAlreadyExists]; an update or delete of a missing one fails with
// [ErrRecordNotFound]; a put creates or updates, whichever applies. The
// batch is one revision of the repo, with one op per write that changes its
// record, and the repo's syncers are notified once, with the new head.
//
// The same call writes a repo in a space whose authority is another host.
// This store then keeps the repo, its commit and its operation log as it
// does for any repo, but holds no row for the space itself: the space's
// revision, writer set and syncers belong to its authority, which is told of
// the repo's new state through the repo-update outbox. A space whose
// authority is hosted here and that doesn't exist is [ErrSpaceNotFound].
func (s *Store) ApplyWrites(
	ctx context.Context,
	spaceURI habitat_syntax.SpaceURI,
	repo syntax.DID,
	writes []Write,
) ([]WriteResult, error) {
	return s.applyWrites(ctx, "spaces.ApplyWrites", spaceURI, repo, batch(writes...))
}

// planWrites returns the writes of a batch. applyWrites calls it inside the
// batch's transaction, holding the repo's lock, so a batch worked out from
// the repo's records (see [Store.ClearRepo]) is worked out from exactly the
// records it then writes.
type planWrites func(tx *gorm.DB) ([]Write, error)

// batch is the plan of a batch whose writes are known in advance.
func batch(writes ...Write) planWrites {
	return func(*gorm.DB) ([]Write, error) { return writes, nil }
}

// applyWrites is the store's one write path: every record write, from a
// single put to a repo import, is a batch applied here, under the repo's lock
// and in one transaction, as one revision of the repo and of its space.
//
// A batch for a space this store holds no row for, whose authority is another
// host, is remote: it neither advances the space's revision nor tells local
// syncers, which only exist for spaces hosted here; its authority is told
// through the repo-update outbox instead. spanName names the trace span after
// the store method called.
func (s *Store) applyWrites(
	ctx context.Context,
	spanName string,
	spaceURI habitat_syntax.SpaceURI,
	repo syntax.DID,
	plan planWrites,
) (_ []WriteResult, err error) {
	ctx, span := tracer.Start(ctx, spanName, trace.WithAttributes(
		telemetry.Space(spaceURI),
		telemetry.Repo(repo),
	))
	defer func() { telemetry.End(span, err) }()
	hosted, err := s.CheckSpaceExists(ctx, spaceURI)
	if err != nil {
		return nil, fmt.Errorf("failed to get space: %w", err)
	}
	remote := false
	if !hosted {
		// A space whose authority is hosted here is ours to hold, so one that
		// doesn't exist is not found rather than remote.
		if remote, err = s.spaceHostedElsewhere(ctx, spaceURI); err != nil {
			return nil, err
		}
	}
	span.SetAttributes(attribute.Bool("habitat.space.remote", remote))

	var results []WriteResult
	var headRev syntax.TID
	var headHash []byte
	var prevSpaceRev, spaceRev syntax.TID
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockRepo(tx, spaceURI, repo); err != nil {
			return err
		}
		writes, err := plan(tx)
		if err != nil {
			return err
		}
		span.SetAttributes(attribute.Int("habitat.writes", len(writes)))
		h, head, err := loadRepoHashForWrite(tx, spaceURI, repo)
		if err != nil {
			return fmt.Errorf("failed to load repo hash: %w", err)
		}
		// The batch is one revision of the repo, which sorts after its head
		// whichever instance's clock minted that. Its ops are numbered in
		// the order they apply.
		rev := revAfter(s.clock, head)
		results = make([]WriteResult, len(writes))
		ops := 0
		var observed []ObservedOp
		for i, w := range writes {
			var op *spaceOp
			var prev datatypes.JSON
			results[i], op, prev, err = s.applyWrite(tx, spaceURI, repo, rev, w, &h)
			if err != nil {
				return err
			}
			if op == nil {
				continue
			}
			if s.observer != nil {
				observed = append(observed, observedOpOf(op, w, prev))
			}
			op.Idx = ops
			ops++
			if err := tx.Create(op).Error; err != nil {
				return fmt.Errorf("log op: %w", err)
			}
			if err := putEvent(tx, commitEventOf(*op)); err != nil {
				return err
			}
		}
		if ops == 0 {
			// Nothing changed, so the repo takes no revision.
			return nil
		}
		headRev = rev
		headHash = h.Sum()
		// The batch is one revision of the space, however many records it wrote.
		if remote {
			// The authority learns of the write from this repo's host, so the
			// announcement commits with the write.
			if err := s.repoUpdates.QueueRepoUpdate(
				ctx, tx, spaceURI, repo, headRev,
			); err != nil {
				return fmt.Errorf("queue repo update: %w", err)
			}
		} else {
			prevSpaceRev, spaceRev, err = s.advanceSpaceRev(tx, spaceURI)
			if err != nil {
				return err
			}
		}
		// The row is kept when the last record goes: an empty repo stays in
		// the writer set and answers with the empty digest at its new rev.
		if err := saveRepoHash(tx, spaceURI, repo, h, headRev, spaceRev); err != nil {
			return err
		}
		if s.observer == nil {
			return nil
		}
		if err := s.observer.ObserveWrites(ctx, tx, spaceURI, repo, observed); err != nil {
			return fmt.Errorf("observe writes: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("apply writes: %w", err)
	}
	var uris []habitat_syntax.SpaceRecordURI
	for _, r := range results {
		if r.URI != "" {
			uris = append(uris, r.URI)
		}
	}
	span.SetAttributes(telemetry.RecordURIs(uris))
	if len(uris) == 1 {
		span.SetAttributes(telemetry.Record(uris[0])...)
	}
	if headRev != "" {
		span.SetAttributes(telemetry.Rev(headRev.String()))
		if !remote {
			// Best-effort: notify registered syncers that this repo advanced.
			s.notifier.NotifyWrite(
				ctx, spaceURI, repo, headRev, headHash, spaceRev, prevSpaceRev)
		}
		s.wakeEvents()
	}
	return results, nil
}

// commitEventOf is the event log's entry for an op applied here: the latest
// write of the op's record.
func commitEventOf(op spaceOp) spaceEvent {
	event := spaceEvent{
		SpaceRef:   op.SpaceRef,
		Kind:       eventCommit,
		Repo:       op.Repo,
		Collection: op.Collection,
		Rkey:       op.Rkey,
		Rev:        op.Rev,
		Idx:        op.Idx,
		Operation:  WriteUpdate,
		Cid:        op.Cid,
		Time:       time.Now(),
	}
	switch {
	case op.Cid == "":
		event.Operation = WriteDelete
	case op.Prev == "":
		event.Operation = WriteCreate
	}
	return event
}

// applyWrite applies one write of a batch at rev and folds it into the repo's
// LtHash h. A put is resolved here, against the record as the batch has left
// it so far: it creates the record if there is none and updates it otherwise.
// It returns the op to log, or nil for a write that leaves the record as it
// was, an update or put of the value it already holds, which is no op, and the
// JSON the record held before the write (nil if there was none).
func (s *Store) applyWrite(
	tx *gorm.DB,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	rev syntax.TID,
	w Write,
	h *spacecommit.LtHash,
) (WriteResult, *spaceOp, datatypes.JSON, error) {
	rkey := w.Rkey
	if rkey == "" && (w.Action == WriteCreate || w.Action == WritePut) {
		// Its own TID, not the rev, which the batch's other writes share.
		rkey = syntax.RecordKey(s.clock.Next())
	}
	uri := habitat_syntax.ConstructSpaceRecordURI(space, repo, w.Collection, rkey)
	var existing spaceRecord
	err := tx.
		Scopes(habitat_syntax.InSpace(space)).
		Where("repo = ? AND collection = ? AND rkey = ?", repo, w.Collection, rkey).
		First(&existing).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return WriteResult{}, nil, nil, fmt.Errorf("failed to get existing record: %w", err)
	}
	exists := err == nil
	if w.SwapCID != "" && (!exists || existing.Cid != w.SwapCID) {
		return WriteResult{}, nil, nil, fmt.Errorf("%s: %w", uri, ErrRecordChanged)
	}
	op := &spaceOp{
		SpaceRef:   habitat_syntax.ToModel(space),
		Repo:       repo,
		Rev:        rev,
		Collection: w.Collection,
		Rkey:       rkey,
		Prev:       existing.Cid,
	}

	switch w.Action {
	case WriteCreate:
		if exists {
			return WriteResult{}, nil, nil, fmt.Errorf("%s: %w", uri, ErrRecordAlreadyExists)
		}
	case WriteUpdate:
		if !exists {
			return WriteResult{}, nil, nil, fmt.Errorf("%s: %w", uri, ErrRecordNotFound)
		}
	case WritePut:
	case WriteDelete:
		if !exists {
			return WriteResult{}, nil, nil, fmt.Errorf("%s: %w", uri, ErrRecordNotFound)
		}
		// The row goes for good: the log keeps that the record was deleted,
		// not what it held.
		if err := tx.
			Scopes(habitat_syntax.InSpace(space)).
			Where("repo = ? AND collection = ? AND rkey = ?", repo, w.Collection, rkey).
			Delete(&spaceRecord{}).Error; err != nil {
			return WriteResult{}, nil, nil, fmt.Errorf("delete record: %w", err)
		}
		h.Remove(spacecommit.RecordElement(w.Collection, rkey, existing.Cid))
		// A deleted record no longer authorizes reads of the blobs it referenced.
		if err := setBlobRefs(tx, space, repo, w.Collection, rkey, nil); err != nil {
			return WriteResult{}, nil, nil, err
		}
		return WriteResult{URI: uri}, op, existing.ValueJSON, nil
	default:
		return WriteResult{}, nil, nil, fmt.Errorf("unknown write action %q", w.Action)
	}

	newCid := w.Value.cid
	result := WriteResult{URI: uri, Cid: &newCid}
	if exists {
		if existing.Cid == newCid.String() {
			return result, nil, nil, nil
		}
		h.Remove(spacecommit.RecordElement(w.Collection, rkey, existing.Cid))
	}
	h.Add(spacecommit.RecordElement(w.Collection, rkey, newCid.String()))
	if err := tx.Save(&spaceRecord{
		Repo:       repo,
		SpaceRef:   habitat_syntax.ToModel(space),
		Collection: w.Collection,
		Rkey:       rkey,
		ValueJSON:  w.Value.json,
		Rev:        rev,
		Cid:        newCid.String(),
	}).Error; err != nil {
		return WriteResult{}, nil, nil, fmt.Errorf("failed to save record: %w", err)
	}
	// Clear this record's prior blob references and set them to exactly what
	// its new value references.
	if err := setBlobRefs(tx, space, repo, w.Collection, rkey, w.Value.blobs); err != nil {
		return WriteResult{}, nil, nil, err
	}
	op.Cid = newCid.String()
	return result, op, existing.ValueJSON, nil
}
