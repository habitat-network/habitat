package spaces

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ObservedOp is one applied op of a batch, as stored. The batch's space
// (authority, type and key) and repo are passed beside the ops, to
// [WriteObserver.ObserveWrites].
type ObservedOp struct {
	// Action is WriteCreate, WriteUpdate or WriteDelete: a put is resolved
	// to the one it was.
	Action     WriteAction
	Collection syntax.NSID
	Rkey       syntax.RecordKey
	// Value is the record's JSON as stored; nil for a delete.
	Value datatypes.JSON
	// Prev is the JSON of the value replaced or deleted; nil for a create.
	Prev datatypes.JSON
}

// WriteObserver sees every batch of record writes a [Store] applies, local or
// to a space hosted elsewhere, including repo imports and clears, but not
// external writers' records fetched by a remote sync. It is called inside the
// batch's transaction, after the ops are stored and before commit, with tx
// bound to that transaction, and only when at least one op applied: a batch
// that changes nothing is not observed. ops are in the order they applied. An
// error rolls the batch back, and what the observer wrote in tx commits or
// rolls back with it, including with a caller's transaction the store was
// bound to by [Store.WithTx].
type WriteObserver interface {
	ObserveWrites(
		ctx context.Context,
		tx *gorm.DB,
		space habitat_syntax.SpaceURI,
		repo syntax.DID,
		ops []ObservedOp,
	) error
}

// StoreOption configures a [Store] made by [NewStore].
type StoreOption func(*Store)

// WithWriteObserver has the store call o for every batch it applies. Copies
// made by [Store.WithTx] call it too.
func WithWriteObserver(o WriteObserver) StoreOption {
	return func(s *Store) { s.observer = o }
}

// observedOpOf is the observed form of an op applied by [Store.applyWrite],
// whose write was w and whose record held prev before it.
func observedOpOf(op *spaceOp, w Write, prev datatypes.JSON) ObservedOp {
	observed := ObservedOp{
		Action:     WriteUpdate,
		Collection: op.Collection,
		Rkey:       op.Rkey,
		Value:      w.Value.json,
		Prev:       prev,
	}
	switch {
	case op.Cid == "":
		observed.Action = WriteDelete
		observed.Value = nil
	case op.Prev == "":
		observed.Action = WriteCreate
		observed.Prev = nil
	}
	return observed
}
