package spaces

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/datatypes"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// EventSeq is a position in the host's event log: the sequence the
// network.habitat.space.subscribe stream is ordered and resumed by. Seqs
// increase but are not contiguous. 0 is never assigned; a row holding it is
// pending (see [Store.SequenceEvents]).
type EventSeq int64

// Event is one entry of the host's event log: a [CommitEvent] or a
// [SpaceDeletedEvent].
type Event interface {
	isEvent()
	// EventSeq is the event's position in the log.
	EventSeq() EventSeq
	// EventSpace is the space the event belongs to.
	EventSpace() habitat_syntax.SpaceURI
}

// CommitEvent is a record's latest write. The log is compacted: a record has
// one event, at the seq of its latest write, so earlier versions drop out.
// A record written again after being deleted is one event again, its
// create.
type CommitEvent struct {
	Seq        EventSeq
	Space      habitat_syntax.SpaceURI
	Repo       syntax.DID
	Collection syntax.NSID
	Rkey       syntax.RecordKey
	Rev        syntax.TID
	Operation  WriteAction
	// Value and Cid are unset for WriteDelete.
	Value map[string]any
	Cid   cid.Cid
	// Time is when the write was stored.
	Time time.Time
}

// SpaceDeletedEvent is the deletion of a space.
type SpaceDeletedEvent struct {
	Seq   EventSeq
	Space habitat_syntax.SpaceURI
	Time  time.Time
}

func (CommitEvent) isEvent()                                    {}
func (e CommitEvent) EventSeq() EventSeq                        { return e.Seq }
func (e CommitEvent) EventSpace() habitat_syntax.SpaceURI       { return e.Space }
func (SpaceDeletedEvent) isEvent()                              {}
func (e SpaceDeletedEvent) EventSeq() EventSeq                  { return e.Seq }
func (e SpaceDeletedEvent) EventSpace() habitat_syntax.SpaceURI { return e.Space }

// EventFilter narrows [Store.ListEvents]. Each field matches everything when
// empty, and the fields are ANDed. Repos and the collection fields only apply
// to [CommitEvent]s; a [SpaceDeletedEvent] is matched by Spaces alone.
type EventFilter struct {
	Spaces []habitat_syntax.SpaceURI
	Repos  []syntax.DID
	// Collections are exact collection NSIDs, and CollectionPrefixes are
	// prefixes ending in "." (from a "<prefix>.*" pattern); a commit matches
	// if its collection matches either.
	Collections        []syntax.NSID
	CollectionPrefixes []string
}

// eventKind says what a [spaceEvent] is about, and for a commit, where the
// record's value is kept.
type eventKind string

const (
	// eventCommit is a write to a record this host holds ([spaceRecord]).
	eventCommit eventKind = "commit"
	// eventRemoteCommit is a write to a record an external writer holds on
	// its own PDS, as fetched from there ([spaceRemoteRecord]).
	eventRemoteCommit eventKind = "remote_commit"
	// eventSpaceDeleted is the deletion of a space. Its record key is empty.
	eventSpaceDeleted eventKind = "space_deleted"
)

// spaceEvent is one entry of the host's event log. The log is compacted by
// its key: a record has one row, rewritten by each write to it, and a space
// has one row for its deletion. A write leaves the row pending (Seq 0) and
// [Store.SequenceEvents] numbers it once the write has committed.
//
// A commit's value is not kept here. It is the record's current value, read
// from the table Kind names when the event is listed, which is the version
// the event is about because both are rewritten by the same write.
type spaceEvent struct {
	// SpaceRef holds the parts of Space and is part of the key.
	SpaceRef   habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Kind       eventKind                    `gorm:"primaryKey"`
	Repo       syntax.DID                   `gorm:"primaryKey"`
	Collection syntax.NSID                  `gorm:"primaryKey"`
	Rkey       syntax.RecordKey             `gorm:"primaryKey"`
	// Seq is the event's position in the log; 0 while it is pending.
	Seq EventSeq `gorm:"not null;default:0;index"`
	// Rev and Idx order pending events: the revision of the write, and for a
	// write through this host its position in its batch. A space deletion
	// takes a revision from the store's clock.
	Rev syntax.TID
	Idx int
	// Operation is what the write did to the record: create, update or
	// delete. Empty for a space deletion.
	Operation WriteAction
	// Cid is the record's CID after the write, empty for a delete.
	Cid string
	// Time is when the write was stored, or the space deleted.
	Time time.Time
}

// eventKey scopes a query to one event row.
func eventKey(e spaceEvent) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Scopes(habitat_syntax.InSpace(e.SpaceRef.URI())).
			Where("kind = ? AND repo = ? AND collection = ? AND rkey = ?",
				e.Kind, e.Repo, e.Collection, e.Rkey)
	}
}

// putEvent writes event as its key's entry in the log, pending a seq. It
// replaces the entry the key had, which drops out of the log.
func putEvent(tx *gorm.DB, event spaceEvent) error {
	event.Seq = 0
	if err := tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "space_owner"}, {Name: "space_type"}, {Name: "space_skey"},
			{Name: "kind"}, {Name: "repo"}, {Name: "collection"}, {Name: "rkey"},
		},
		DoUpdates: clause.AssignmentColumns(
			[]string{"seq", "rev", "idx", "operation", "cid", "time"}),
	}).Create(&event).Error; err != nil {
		return fmt.Errorf("log event: %w", err)
	}
	return nil
}

// spaceEventSeq is the event log's counter: a single row holding the latest
// seq [Store.SequenceEvents] assigned. Sequencing locks it, so sequencers
// (from any pear instance) run one at a time and their seqs commit in order.
type spaceEventSeq struct {
	ID  int `gorm:"primaryKey;autoIncrement:false"`
	Seq EventSeq
}

const (
	// eventSeqRow is the ID of spaceEventSeq's only row.
	eventSeqRow = 1
	// sequenceBatchSize caps how many rows one sequencing transaction numbers,
	// so a large backlog is worked through in bounded transactions.
	sequenceBatchSize = 500
)

// SequenceEvents gives every committed event that has no seq yet the next
// seqs of the event log, and returns the log's head: its latest seq, or 0
// when it is empty. Writes leave their event pending rather than taking a
// seq themselves, so they never contend on the log; sequencing runs on its
// own and only ever sees committed rows, which is what keeps seqs becoming
// visible in order. Events are sequenced in the order of their revisions,
// and those of one batch in the order it applied them.
func (s *Store) SequenceEvents(ctx context.Context) (EventSeq, error) {
	run, err := s.SequencePending(ctx)
	if err != nil {
		return 0, err
	}
	return run.Head, nil
}

// SequencePending is [Store.SequenceEvents] that also reports whether the
// run had to leave events pending because writes in flight held their rows.
func (s *Store) SequencePending(ctx context.Context) (run Sequenced, err error) {
	ctx, span := tracer.Start(ctx, "spaces.SequenceEvents")
	defer func() { telemetry.End(span, err) }()
	db := s.db.WithContext(ctx)
	sequenced, locked := 0, false
	for {
		pending, err := hasPendingEvents(db)
		if err != nil {
			return Sequenced{}, err
		}
		if !pending {
			break
		}
		n, err := sequenceBatch(db)
		if err != nil {
			return Sequenced{}, err
		}
		sequenced += n
		if n == 0 {
			// Everything pending is locked by in-flight writes. One that
			// commits leaves its event pending again, for the run that
			// follows it; one that rolls back leaves it for whoever acts on
			// this report.
			locked = true
			break
		}
	}
	span.SetAttributes(
		attribute.Int("habitat.events.sequenced", sequenced),
		attribute.Bool("habitat.events.locked", locked),
	)
	var row spaceEventSeq
	if err := db.Where("id = ?", eventSeqRow).Limit(1).Find(&row).Error; err != nil {
		return Sequenced{}, fmt.Errorf("read event log head: %w", err)
	}
	return Sequenced{Head: row.Seq, Locked: locked}, nil
}

// hasPendingEvents reports whether any committed event is waiting for a seq.
// It takes no locks, so a SequenceEvents with nothing to do never writes.
func hasPendingEvents(db *gorm.DB) (bool, error) {
	var kinds []string
	if err := db.Model(&spaceEvent{}).
		Where("seq = 0").Limit(1).Pluck("kind", &kinds).Error; err != nil {
		return false, fmt.Errorf("check pending events: %w", err)
	}
	return len(kinds) > 0, nil
}

// sequenceBatch numbers up to sequenceBatchSize pending events in one
// transaction and returns how many it numbered.
//
// The counter row's lock, held until commit, is what orders seqs: a seq only
// becomes visible once every lower one has committed. Pending rows are locked
// with SKIP LOCKED, so the sequencer never waits on a writer: a row an
// in-flight write holds is about to be rewritten and left pending again (or,
// if that write rolls back, is still pending), so a later batch numbers it.
func sequenceBatch(db *gorm.DB) (int, error) {
	n := 0
	err := db.Transaction(func(tx *gorm.DB) error {
		var head EventSeq
		// An upsert, so the counter row needn't be seeded, that locks it.
		if err := tx.Raw(
			`INSERT INTO space_event_seqs (id, seq) VALUES (?, 0)
			ON CONFLICT (id) DO UPDATE SET seq = space_event_seqs.seq
			RETURNING seq`,
			eventSeqRow,
		).Scan(&head).Error; err != nil {
			return fmt.Errorf("lock event log: %w", err)
		}
		var pending []spaceEvent
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Select("space_owner", "space_type", "space_skey",
				"kind", "repo", "collection", "rkey", "rev", "idx").
			Where("seq = 0").
			// The last three only make the order stable.
			Order("rev ASC, idx ASC, repo ASC, collection ASC, rkey ASC").
			Limit(sequenceBatchSize).
			Find(&pending).Error; err != nil {
			return fmt.Errorf("list pending events: %w", err)
		}
		for _, e := range pending {
			head++
			if err := tx.Model(&spaceEvent{}).Scopes(eventKey(e)).
				Update("seq", head).Error; err != nil {
				return fmt.Errorf("sequence event: %w", err)
			}
		}
		n = len(pending)
		if n == 0 {
			return nil
		}
		if err := tx.Model(&spaceEventSeq{}).Where("id = ?", eventSeqRow).
			Update("seq", head).Error; err != nil {
			return err
		}
		if tx.Name() != "postgres" {
			return nil
		}
		// Delivered when this commits, to every pear instance's
		// [EventLog.Run], so their readers see the new events without
		// polling for them.
		return tx.Exec(`SELECT pg_notify(?, ?)`, eventsChannel, fmt.Sprint(head)).Error
	})
	if err != nil {
		return 0, fmt.Errorf("sequence events: %w", err)
	}
	return n, nil
}

// listedEvent is a log entry with its record's current value, as
// [Store.ListEvents] reads them together.
type listedEvent struct {
	Event spaceEvent `gorm:"embedded"`
	// ValueJSON is the value of a record this host holds, and RemoteValue
	// the DAG-CBOR value of one fetched from an external writer. Both are
	// empty for a delete and a space deletion.
	ValueJSON   datatypes.JSON
	RemoteValue []byte
}

// ListEvents returns the sequenced events at seq >= cursor that match
// filter, in seq order, at most limit of them. Fewer than limit means the
// caller has reached the head.
//
// The log is one table and this is one statement over it. Seqs become
// visible in order, so the statement sees a prefix of the log and a caller
// that moves its cursor past what it was given skips nothing.
func (s *Store) ListEvents(
	ctx context.Context,
	filter EventFilter,
	cursor EventSeq,
	limit int,
) (_ []Event, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ListEvents", trace.WithAttributes(
		attribute.Int64("habitat.events.cursor", int64(cursor)),
		attribute.Int("habitat.limit", limit),
	))
	defer func() { telemetry.End(span, err) }()
	if limit <= 0 {
		limit = 100
	}
	// 0 marks a pending row, which isn't in the log yet.
	cursor = max(cursor, 1)

	query := s.db.WithContext(ctx).Table("space_events AS e").
		Select("e.*, r.value_json AS value_json, rr.value AS remote_value").
		Joins("LEFT JOIN space_records AS r ON e.kind = ? AND "+eventRecord("r"), eventCommit).
		Joins("LEFT JOIN space_remote_records AS rr ON e.kind = ? AND "+eventRecord("rr"),
			eventRemoteCommit).
		Where("e.seq >= ?", cursor)
	if len(filter.Spaces) > 0 {
		query = query.Where(
			"(e.space_owner, e.space_type, e.space_skey) IN ?",
			spaceRefTuples(filter.Spaces),
		)
	}
	// Repos and collections narrow commits only.
	commits := s.db.Where("1 = 1")
	narrowed := false
	if len(filter.Repos) > 0 {
		commits = commits.Where("e.repo IN ?", filter.Repos)
		narrowed = true
	}
	if cond, args := collectionCondition(filter); cond != "" {
		commits = commits.Where(cond, args...)
		narrowed = true
	}
	if narrowed {
		query = query.Where(s.db.Where("e.kind = ?", eventSpaceDeleted).Or(commits))
	}
	var rows []listedEvent
	if err := query.Order("e.seq ASC").Limit(limit).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}

	events := make([]Event, len(rows))
	for i, row := range rows {
		if row.Event.Kind == eventSpaceDeleted {
			events[i] = SpaceDeletedEvent{
				Seq:   row.Event.Seq,
				Space: row.Event.SpaceRef.URI(),
				Time:  row.Event.Time,
			}
			continue
		}
		event, err := commitEvent(row)
		if err != nil {
			return nil, err
		}
		events[i] = event
	}
	span.SetAttributes(attribute.Int("habitat.events", len(events)))
	return events, nil
}

// eventRecord is the SQL condition joining the log, aliased e, to the row
// of the record an event is about, in a records table aliased alias.
func eventRecord(alias string) string {
	conds := make([]string, 0, 6)
	for _, column := range []string{
		"space_owner", "space_type", "space_skey", "repo", "collection", "rkey",
	} {
		conds = append(conds, alias+"."+column+" = e."+column)
	}
	return strings.Join(conds, " AND ")
}

// collectionCondition is filter's collection constraint on the log, aliased
// e, as one SQL condition, or "" when it has none.
func collectionCondition(filter EventFilter) (string, []any) {
	var conds []string
	var args []any
	if len(filter.Collections) > 0 {
		conds = append(conds, "e.collection IN ?")
		args = append(args, filter.Collections)
	}
	for _, prefix := range filter.CollectionPrefixes {
		conds = append(conds, `e.collection LIKE ? ESCAPE '\'`)
		args = append(args, escapeLike(prefix)+"%")
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "(" + strings.Join(conds, " OR ") + ")", args
}

// commitEvent is a commit's log entry, with its record's value, as an event.
func commitEvent(row listedEvent) (CommitEvent, error) {
	e := row.Event
	event := CommitEvent{
		Seq:        e.Seq,
		Space:      e.SpaceRef.URI(),
		Repo:       e.Repo,
		Collection: e.Collection,
		Rkey:       e.Rkey,
		Rev:        e.Rev,
		Operation:  e.Operation,
		Time:       e.Time,
	}
	valueJSON := row.ValueJSON
	if e.Kind == eventRemoteCommit && len(row.RemoteValue) > 0 {
		// Remote records keep their CBOR value; events carry JSON.
		var err error
		if valueJSON, err = cborToJSON(row.RemoteValue); err != nil {
			return CommitEvent{}, fmt.Errorf("convert remote record %s: %w", e.Rev, err)
		}
	}
	if e.Operation == WriteDelete || len(valueJSON) == 0 {
		// A write whose record is gone all the same is its delete: a host
		// that predates this table deletes records without logging here.
		event.Operation = WriteDelete
		return event, nil
	}
	value, err := atdata.UnmarshalJSON(valueJSON)
	if err != nil {
		return CommitEvent{}, fmt.Errorf("decode record %s: %w", e.Rev, err)
	}
	c, err := cid.Parse(e.Cid)
	if err != nil {
		return CommitEvent{}, fmt.Errorf("parse record cid %s: %w", e.Rev, err)
	}
	event.Value = value
	event.Cid = c
	return event, nil
}

// spaceRefTuples is the (owner, type, skey) of each space, for matching rows
// with a row-value IN condition.
func spaceRefTuples(spaces []habitat_syntax.SpaceURI) [][]any {
	tuples := make([][]any, len(spaces))
	for i, space := range spaces {
		ref := habitat_syntax.ToModel(space)
		tuples[i] = []any{ref.Owner, ref.Type, ref.Skey}
	}
	return tuples
}
