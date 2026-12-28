package credentials

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/google/uuid"
)

const (
	outcomeOK     = "ok"
	outcomeDenied = "denied"
	outcomeError  = "error"

	eventFlushSize     = 100
	eventFlushInterval = 5 * time.Second
	// eventFlushTimeout bounds one background flush, so a stuck database
	// cannot hang Close.
	eventFlushTimeout = 30 * time.Second
	// maxBufferedEvents caps the buffer while writes fail; the oldest
	// events beyond it are dropped, and the drop logged.
	maxBufferedEvents = 10_000
	defaultEventLimit = 100

	actionClientCreate = "client_create"
	actionClientUpdate = "client_update"
	actionClientDelete = "client_delete"

	// maxEventText caps the free-text columns (host, path, detail).
	maxEventText = 2048
)

// Event is one audit record. It never holds a secret, a query string or
// error text from a provider.
type Event struct {
	At         time.Time
	Org        syntax.DID
	Connection ConnectionID
	Consumer   ConsumerID
	Actor      syntax.DID
	Action     string
	Outcome    string
	Method     string
	Host       string
	Path       string
	Detail     string
}

// eventBuffer holds high-volume events until the next flush.
type eventBuffer struct {
	mu   sync.Mutex
	rows []eventRow
	// closed is set by Close: later events are written directly.
	closed bool
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
}

func newEventBuffer() *eventBuffer {
	return &eventBuffer{stop: make(chan struct{}), done: make(chan struct{})}
}

// run flushes every eventFlushInterval until stopped.
func (s *Store) runFlusher() {
	defer close(s.events.done)
	t := time.NewTicker(eventFlushInterval)
	defer t.Stop()
	for {
		select {
		case <-s.events.stop:
			return
		case <-t.C:
			ctx, cancel := context.WithTimeout(context.Background(), eventFlushTimeout)
			if err := s.Flush(ctx); err != nil {
				slog.ErrorContext(ctx, "credentials: flush events", "error", err)
			}
			cancel()
		}
	}
}

// Close stops the background flusher and writes the buffered events. Events
// recorded after Close are written as they are recorded.
func (s *Store) Close() error {
	s.events.once.Do(func() {
		s.events.mu.Lock()
		s.events.closed = true
		s.events.mu.Unlock()
		close(s.events.stop)
		<-s.events.done
	})
	return s.Flush(context.Background())
}

func (e Event) buffered() bool {
	return e.Outcome == outcomeOK && e.Consumer.Internal() &&
		(e.Action == string(ActionProxy) || e.Action == string(ActionVerify))
}

// record writes an audit event: buffered for internal proxy and verify successes,
// otherwise before it returns. A failed write is logged, not returned: the
// audit trail must not turn a use into a failure after the fact.
func (s *Store) record(ctx context.Context, e Event) {
	if i := strings.IndexAny(e.Path, "?#"); i >= 0 {
		e.Path = e.Path[:i]
	}
	// Fields come from callers and sources: keep them storable on every
	// dialect, or the event would be lost after the use it records.
	row := eventRow{
		ID:           uuid.NewString(),
		At:           s.now(),
		OrgDID:       eventText(string(e.Org), 255),
		ConnectionID: eventText(string(e.Connection), 36),
		Consumer:     eventText(string(e.Consumer), 255),
		ActorDID:     eventText(string(e.Actor), 255),
		Action:       eventText(e.Action, 64),
		Outcome:      eventText(e.Outcome, 64),
		Method:       eventText(e.Method, 16),
		Host:         eventText(e.Host, maxEventText),
		Path:         eventText(e.Path, maxEventText),
		Detail:       eventText(e.Detail, maxEventText),
	}
	if e.buffered() {
		s.events.mu.Lock()
		if s.events.closed {
			s.events.mu.Unlock()
			s.writeEvent(ctx, row)
			return
		}
		s.events.rows = append(s.events.rows, row)
		// Every eventFlushSize events, not on each one past it, so a
		// failing database does not cost every use a write.
		full := len(s.events.rows)%eventFlushSize == 0
		s.events.mu.Unlock()
		if full {
			if err := s.Flush(context.WithoutCancel(ctx)); err != nil {
				slog.ErrorContext(context.Background(), "credentials: flush events", "error", err)
			}
		}
		return
	}
	s.writeEvent(ctx, row)
}

func (s *Store) writeEvent(ctx context.Context, row eventRow) {
	if err := s.db.WithContext(context.WithoutCancel(ctx)).Create(&row).Error; err != nil {
		slog.ErrorContext(ctx, "credentials: write event", "action", row.Action, "error", err)
	}
}

// eventText makes v valid UTF-8 without NUL, which Postgres text rejects,
// and at most limit bytes, cut on a rune boundary.
func eventText(v string, limit int) string {
	v = strings.ToValidUTF8(strings.ReplaceAll(v, "\x00", ""), "\uFFFD")
	if len(v) <= limit {
		return v
	}
	for limit > 0 && !utf8.RuneStart(v[limit]) {
		limit--
	}
	return v[:limit]
}

// Flush writes buffered events.
func (s *Store) Flush(ctx context.Context) error {
	s.events.mu.Lock()
	rows := s.events.rows
	s.events.rows = nil
	s.events.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	if err := s.db.WithContext(ctx).CreateInBatches(rows, eventFlushSize).Error; err != nil {
		s.events.mu.Lock()
		s.events.rows = append(rows, s.events.rows...)
		dropped := len(s.events.rows) - maxBufferedEvents
		if dropped > 0 {
			s.events.rows = slices.Delete(s.events.rows, 0, dropped)
		}
		s.events.mu.Unlock()
		if dropped > 0 {
			slog.ErrorContext(ctx, "credentials: dropped buffered events", "dropped", dropped)
		}
		return err
	}
	return nil
}

// ListEvents lists the org's events, newest first, older than before (zero
// means now). An empty conn lists every connection of the org.
func (s *Store) ListEvents(
	ctx context.Context,
	org syntax.DID,
	conn ConnectionID,
	limit int,
	before time.Time,
) ([]Event, error) {
	if limit <= 0 {
		limit = defaultEventLimit
	}
	q := s.db.WithContext(ctx).Where("org_did = ?", org)
	if before.IsZero() {
		q = q.Where("at <= ?", s.now().UTC())
	} else {
		q = q.Where("at < ?", before.UTC())
	}
	if conn != "" {
		q = q.Where("connection_id = ?", conn)
	}
	var rows []eventRow
	if err := q.Order("at DESC, id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(rows))
	for _, r := range rows {
		out = append(out, Event{
			At:         r.At,
			Org:        syntax.DID(r.OrgDID),
			Connection: ConnectionID(r.ConnectionID),
			Consumer:   ConsumerID(r.Consumer),
			Actor:      syntax.DID(r.ActorDID),
			Action:     r.Action,
			Outcome:    r.Outcome,
			Method:     r.Method,
			Host:       r.Host,
			Path:       r.Path,
			Detail:     r.Detail,
		})
	}
	return out, nil
}

// PruneEvents deletes events older than olderThan and returns how many.
func (s *Store) PruneEvents(ctx context.Context, olderThan time.Duration) (int64, error) {
	res := s.db.WithContext(ctx).
		Where("at < ?", s.now().Add(-olderThan).UTC()).Delete(&eventRow{})
	return res.RowsAffected, res.Error
}
