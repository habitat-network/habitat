package credentials

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/google/uuid"
)

const (
	outcomeOK     = "ok"
	outcomeDenied = "denied"
	outcomeError  = "error"

	eventFlushSize     = 100
	eventFlushInterval = 5 * time.Second
	defaultEventLimit  = 100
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
	stop chan struct{}
	done chan struct{}
	once sync.Once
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
			if err := s.Flush(context.Background()); err != nil {
				slog.ErrorContext(context.Background(), "credentials: flush events", "error", err)
			}
		}
	}
}

// Close stops the background flusher and writes the buffered events.
func (s *Store) Close() error {
	s.events.once.Do(func() {
		close(s.events.stop)
		<-s.events.done
	})
	return s.Flush(context.Background())
}

func (e Event) buffered() bool {
	return e.Outcome == outcomeOK && e.Action == string(ActionProxy) && e.Consumer.Internal()
}

// record writes an audit event: buffered for internal proxy successes,
// otherwise before it returns. A failed write is logged, not returned: the
// audit trail must not turn a use into a failure after the fact.
func (s *Store) record(ctx context.Context, e Event) {
	if i := strings.IndexAny(e.Path, "?#"); i >= 0 {
		e.Path = e.Path[:i]
	}
	row := eventRow{
		ID:           uuid.NewString(),
		At:           s.now().UTC(),
		OrgDID:       string(e.Org),
		ConnectionID: string(e.Connection),
		Consumer:     string(e.Consumer),
		ActorDID:     string(e.Actor),
		Action:       e.Action,
		Outcome:      e.Outcome,
		Method:       e.Method,
		Host:         e.Host,
		Path:         e.Path,
		Detail:       e.Detail,
	}
	if e.buffered() {
		s.events.mu.Lock()
		s.events.rows = append(s.events.rows, row)
		full := len(s.events.rows) >= eventFlushSize
		s.events.mu.Unlock()
		if full {
			if err := s.Flush(context.WithoutCancel(ctx)); err != nil {
				slog.ErrorContext(context.Background(), "credentials: flush events", "error", err)
			}
		}
		return
	}
	if err := s.db.WithContext(context.WithoutCancel(ctx)).Create(&row).Error; err != nil {
		slog.ErrorContext(ctx, "credentials: write event", "action", e.Action, "error", err)
	}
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
		s.events.mu.Unlock()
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
