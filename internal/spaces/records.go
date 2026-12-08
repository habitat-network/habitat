package spaces

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/telemetry"
)

type spaceRecord struct {
	// SpaceRef holds the parts of Space and is the key
	SpaceRef   habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Repo       syntax.DID                   `gorm:"primaryKey"`
	Collection syntax.NSID                  `gorm:"primaryKey"`
	Rkey       syntax.RecordKey             `gorm:"primaryKey"`
	// ValueJSON is the record as JSON in the database's native JSON type. The
	// record's DAG-CBOR block is rebuilt from it when needed (see cbor).
	ValueJSON datatypes.JSON
	// Rev is the revision of the batch that last wrote the record, which the
	// other records of that batch share.
	Rev       syntax.TID
	Cid       string
	CreatedAt time.Time
	UpdatedAt time.Time

	// The event log's columns from before it was a table of its own
	// ([spaceEvent]), no longer written. PrevCid and Seq are unread.
	// DeletedAt still hides the rows a host that predates the event table
	// soft-deletes, which is why the columns stay until none is running: a
	// record is now deleted by removing its row.
	PrevCid   string
	Seq       EventSeq `gorm:"not null;default:0;index"`
	DeletedAt gorm.DeletedAt
}

// Record is a single record within a space
type Record struct {
	// Space is only populated by methods that can return records from more
	// than one space in a single call (e.g. GetRecords); it's the zero value
	// elsewhere, since the caller already supplies the space in that case.
	Space      habitat_syntax.SpaceURI
	Owner      syntax.DID
	Collection syntax.NSID
	Rkey       syntax.RecordKey
	Value      map[string]any
	Rev        string
	Cid        cid.Cid
	UpdatedAt  time.Time
}

func (s *Store) GetRecord(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
) (_ *Record, err error) {
	ctx, span := tracer.Start(ctx, "spaces.GetRecord", trace.WithAttributes(
		telemetry.Record(habitat_syntax.ConstructSpaceRecordURI(uri, repo, collection, rkey))...,
	))
	defer func() {
		if errors.Is(err, ErrRecordNotFound) {
			span.End()
			return
		}
		telemetry.End(span, err)
	}()
	var row spaceRecord
	err = s.db.WithContext(ctx).
		Scopes(habitat_syntax.InSpace(uri)).
		Where("repo = ? AND collection = ? AND rkey = ?", repo, collection, rkey).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// A missing record is an expected outcome (e.g. putRecord checking
		// whether one exists), not a failure, so the span is not marked errored.
		span.SetAttributes(attribute.Bool("habitat.record.found", false))
		return nil, ErrRecordNotFound
	} else if err != nil {
		return nil, err
	}

	value, err := row.decode()
	if err != nil {
		return nil, err
	}

	return &Record{
		Collection: collection,
		Rkey:       row.Rkey,
		Value:      value,
		Rev:        string(row.Rev),
		UpdatedAt:  row.UpdatedAt,
		Cid:        cid.MustParse(row.Cid),
	}, nil
}

// GetRecords batch-fetches the records identified by uris, in one query.
// A uri with no matching record is simply absent from the result (not an
// error); the result order is not guaranteed to match uris. uris may span
// different spaces and collections, so each returned Record carries its
// Space.
func (s *Store) GetRecords(
	ctx context.Context,
	uris []habitat_syntax.SpaceRecordURI,
) (_ []Record, err error) {
	if len(uris) == 0 {
		return nil, nil
	}
	ctx, span := tracer.Start(ctx, "spaces.GetRecords", trace.WithAttributes(
		telemetry.RecordURIs(uris),
	))
	defer func() { telemetry.End(span, err) }()

	conds := make([]string, len(uris))
	// Six arguments per uri. Left to grow rather than sized up front, where
	// the multiplication could overflow.
	var args []any
	for i, uri := range uris {
		ref := habitat_syntax.ToModel(uri.SpaceURI())
		conds[i] = "(space_owner = ? AND space_type = ? AND space_skey = ? AND repo = ? AND collection = ? AND rkey = ?)"
		args = append(args, ref.Owner, ref.Type, ref.Skey, uri.Repo(), uri.Collection(), uri.Rkey())
	}
	where := strings.Join(conds, " OR ")

	var rows []spaceRecord
	if err := s.db.WithContext(ctx).Where(where, args...).Find(&rows).Error; err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.Int("habitat.records.found", len(rows)))

	records := make([]Record, 0, len(rows))
	for _, row := range rows {
		value, err := row.decode()
		if err != nil {
			// A record that can no longer be decoded (e.g. written before
			// write-time validation existed) shouldn't take down the whole
			// batch; skip it and keep going.
			slog.WarnContext(
				ctx, "skipping undecodable record in batch get",
				"space", row.SpaceRef.URI(),
				"repo", row.Repo,
				"collection", row.Collection,
				"rkey", row.Rkey,
				"err", err,
			)
			continue
		}
		records = append(records, Record{
			Space:      row.SpaceRef.URI(),
			Owner:      row.Repo,
			Collection: row.Collection,
			Rkey:       row.Rkey,
			Value:      value,
			Rev:        string(row.Rev),
			UpdatedAt:  row.UpdatedAt,
			Cid:        cid.MustParse(row.Cid),
		})
	}
	return records, nil
}

func (s *Store) ListRecords(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection *syntax.NSID,
) (_ []Record, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ListRecords", trace.WithAttributes(
		telemetry.Space(uri),
		telemetry.Repo(repo),
	))
	defer func() { telemetry.End(span, err) }()
	if collection != nil {
		span.SetAttributes(telemetry.Collection(*collection))
	}
	query := s.db.WithContext(ctx).
		Scopes(habitat_syntax.InSpace(uri)).
		Where("repo = ?", repo)

	if collection != nil {
		query = query.Where("collection = ?", collection)
	}

	var rows []spaceRecord
	if err := query.Order("rkey ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.Int("habitat.records.found", len(rows)))

	records := make([]Record, 0, len(rows))
	for _, row := range rows {
		value, err := row.decode()
		if err != nil {
			// A record that can no longer be decoded (e.g. written before
			// write-time validation existed) shouldn't take down the whole
			// listing; skip it and keep going.
			slog.WarnContext(
				ctx, "skipping undecodable record in list",
				"space", uri,
				"repo", repo,
				"collection", row.Collection,
				"rkey", row.Rkey,
				"err", err,
			)
			continue
		}
		records = append(records, Record{
			Owner:      row.Repo,
			Collection: row.Collection,
			Rkey:       row.Rkey,
			Value:      value,
			Rev:        string(row.Rev),
			UpdatedAt:  row.UpdatedAt,
			Cid:        cid.MustParse(row.Cid),
		})
	}

	return records, nil
}

// ErrInvalidCursor is returned by [Store.ListRecordsPage] for a cursor it
// did not issue.
var ErrInvalidCursor = errors.New("invalid cursor")

// DefaultListLimit and MaxListLimit bound a page of [Store.ListRecordsPage],
// matching the com.atproto.space.listRecords lexicon.
const (
	DefaultListLimit = 50
	MaxListLimit     = 1000
)

// ListRecordsPage returns one page of a repo's records, ordered by
// (collection, rkey), or the reverse when reverse is set. cursor is empty for
// the first page, then the cursor of the previous page; the returned cursor is
// empty once there are no more records. limit is clamped to
// [1, MaxListLimit], and 0 means DefaultListLimit.
func (s *Store) ListRecordsPage(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection *syntax.NSID,
	limit int,
	cursor string,
	reverse bool,
) (_ []Record, next string, err error) {
	ctx, span := tracer.Start(ctx, "spaces.ListRecordsPage", trace.WithAttributes(
		telemetry.Space(uri),
		telemetry.Repo(repo),
	))
	defer func() { telemetry.End(span, err) }()
	if limit <= 0 {
		limit = DefaultListLimit
	}
	limit = min(limit, MaxListLimit)

	query := s.db.WithContext(ctx).
		Scopes(habitat_syntax.InSpace(uri)).
		Where("repo = ?", repo)
	if collection != nil {
		span.SetAttributes(telemetry.Collection(*collection))
		query = query.Where("collection = ?", collection)
	}
	cmp, dir := ">", "ASC"
	if reverse {
		cmp, dir = "<", "DESC"
	}
	if cursor != "" {
		raw, decErr := base64.RawURLEncoding.DecodeString(cursor)
		curColl, curRkey, ok := strings.Cut(string(raw), "\x00")
		if decErr != nil || !ok {
			return nil, "", ErrInvalidCursor
		}
		query = query.Where(
			"(collection "+cmp+" ?) OR (collection = ? AND rkey "+cmp+" ?)",
			curColl, curColl, curRkey,
		)
	}

	var rows []spaceRecord
	if err := query.
		Order("collection " + dir).Order("rkey " + dir).
		Limit(limit + 1).
		Find(&rows).Error; err != nil {
		return nil, "", err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = base64.RawURLEncoding.EncodeToString(
			[]byte(last.Collection.String() + "\x00" + last.Rkey.String()),
		)
	}
	span.SetAttributes(attribute.Int("habitat.records.found", len(rows)))

	records := make([]Record, 0, len(rows))
	for _, row := range rows {
		value, err := row.decode()
		if err != nil {
			slog.WarnContext(
				ctx, "skipping undecodable record in list",
				"space", uri,
				"repo", repo,
				"collection", row.Collection,
				"rkey", row.Rkey,
				"err", err,
			)
			continue
		}
		records = append(records, Record{
			Owner:      row.Repo,
			Collection: row.Collection,
			Rkey:       row.Rkey,
			Value:      value,
			Rev:        string(row.Rev),
			UpdatedAt:  row.UpdatedAt,
			Cid:        cid.MustParse(row.Cid),
		})
	}
	return records, next, nil
}
