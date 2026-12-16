package credentials

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
)

const (
	// jobBatchSize is how many rows a job reads at a time.
	jobBatchSize = 100
	// eventRetention is how long audit events are kept.
	eventRetention = 90 * 24 * time.Hour
)

// RefreshIdleArgs is the job that refreshes connections nobody is using
// before their access tokens expire. See [Store.RefreshIdle].
type RefreshIdleArgs struct{}

func (RefreshIdleArgs) Kind() string { return "credentials_refresh_idle" }

// ReencryptArgs is the job that re-seals credentials with the keyset's
// primary key after a rotation. See [Store.Reencrypt].
type ReencryptArgs struct{}

func (ReencryptArgs) Kind() string { return "credentials_reencrypt" }

// PruneEventsArgs is the job that deletes audit events older than 90 days.
type PruneEventsArgs struct{}

func (PruneEventsArgs) Kind() string { return "credentials_prune_events" }

// Workers returns the River workers for the store's periodic jobs.
func (s *Store) Workers() (
	river.Worker[RefreshIdleArgs],
	river.Worker[ReencryptArgs],
	river.Worker[PruneEventsArgs],
) {
	return &refreshIdleWorker{s: s}, &reencryptWorker{s: s}, &pruneEventsWorker{s: s}
}

type refreshIdleWorker struct {
	river.WorkerDefaults[RefreshIdleArgs]
	s *Store
}

// Timeout leaves room for many sequential refreshes, each bounded by
// refreshTimeout.
func (*refreshIdleWorker) Timeout(*river.Job[RefreshIdleArgs]) time.Duration {
	return 10 * time.Minute
}

func (w *refreshIdleWorker) Work(ctx context.Context, _ *river.Job[RefreshIdleArgs]) error {
	n, err := w.s.RefreshIdle(ctx)
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "credentials: refreshed idle connections", "refreshed", n)
	return nil
}

type reencryptWorker struct {
	river.WorkerDefaults[ReencryptArgs]
	s *Store
}

func (*reencryptWorker) Timeout(*river.Job[ReencryptArgs]) time.Duration {
	return 30 * time.Minute
}

func (w *reencryptWorker) Work(ctx context.Context, _ *river.Job[ReencryptArgs]) error {
	n, err := w.s.Reencrypt(ctx)
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "credentials: re-encrypted with the primary key", "rewritten", n)
	return nil
}

type pruneEventsWorker struct {
	river.WorkerDefaults[PruneEventsArgs]
	s *Store
}

func (*pruneEventsWorker) Timeout(*river.Job[PruneEventsArgs]) time.Duration {
	return 10 * time.Minute
}

func (w *pruneEventsWorker) Work(ctx context.Context, _ *river.Job[PruneEventsArgs]) error {
	n, err := w.s.PruneEvents(ctx, eventRetention)
	if err != nil {
		return fmt.Errorf("credentials: prune events: %w", err)
	}
	slog.InfoContext(ctx, "credentials: pruned audit events", "deleted", n)
	return nil
}

// RefreshIdle refreshes the active connections whose access tokens expire
// within twice the refresh margin, so a connection nobody uses keeps a live
// refresh token, and the next use finds a fresh access token. It returns how
// many credentials changed. A connection that fails to refresh is recorded
// as any failed refresh is, and logged, and the rest go on.
//
// No consumer is behind an idle refresh, so the client is chosen by the
// connection: org connections refresh with the public client, as any
// consumer, internal or not, may be granted them; member connections with
// the private one, since only pear's internal consumers, which may reach
// private hosts, can use them.
func (s *Store) RefreshIdle(ctx context.Context) (int, error) {
	until := s.now().Add(2 * s.margin).UTC()
	refreshed := 0
	last := ""
	for {
		var rows []connectionRow
		if err := s.db.WithContext(ctx).
			Where("status = ? AND expires_at IS NOT NULL AND expires_at <= ? AND id > ?",
				string(StatusActive), until, last).
			Order("id").Limit(jobBatchSize).Find(&rows).Error; err != nil {
			return refreshed, fmt.Errorf("credentials: list idle connections: %w", err)
		}
		for _, row := range rows {
			if s.refreshIdle(ctx, row) {
				refreshed++
			}
		}
		if len(rows) < jobBatchSize {
			return refreshed, ctx.Err()
		}
		last = rows[len(rows)-1].ID
	}
}

// refreshIdle refreshes row and reports whether its credential changed.
func (s *Store) refreshIdle(ctx context.Context, row connectionRow) bool {
	p, ok := s.reg.Get(ProviderID(row.Provider))
	if !ok {
		return false
	}
	if _, ok := p.(Refresher); !ok {
		return false
	}
	client := s.public
	if row.MemberDID != "" {
		client = s.private
	}
	if _, _, err := s.freshWith(ctx, client, row, true); err != nil {
		// Store errors name a failure's class, never a secret.
		slog.WarnContext(ctx, "credentials: idle refresh failed",
			"connection", row.ID, "error", err)
		return false
	}
	cur, err := s.rowByID(ctx, row.ID)
	if err != nil {
		return false
	}
	return cur.CredentialEnc != row.CredentialEnc
}

// sealedColumn is a sealed column of a table, and the value type it holds.
type sealedColumn struct {
	table, column string
	aad           func(id string) string
	newValue      func() any
}

var sealedColumns = []sealedColumn{
	{
		table:    connectionRow{}.TableName(),
		column:   "credential_enc",
		aad:      connectionAAD,
		newValue: func() any { return &Credential{} },
	},
	{
		table:    integrationRow{}.TableName(),
		column:   "secret_enc",
		aad:      integrationAAD,
		newValue: func() any { return &IntegrationSecret{} },
	},
}

// Reencrypt re-seals, with the keyset's primary key, every connection
// credential and integration secret sealed with another key, so a retired
// key can be removed from the keyset once a run has finished. It returns how
// many values it rewrote. A value that cannot be opened is skipped and
// logged by its row's ID. A value written meanwhile is left as written.
func (s *Store) Reencrypt(ctx context.Context) (int, error) {
	total := 0
	for _, col := range sealedColumns {
		n, err := s.reencryptColumn(ctx, col)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (s *Store) reencryptColumn(ctx context.Context, col sealedColumn) (int, error) {
	type sealedRow struct {
		ID  string
		Enc string
	}
	rewritten, skipped := 0, 0
	last := ""
	for {
		var rows []sealedRow
		if err := s.db.WithContext(ctx).Table(col.table).
			Select("id, "+col.column+" AS enc").
			Where(col.column+" <> '' AND id > ?", last).
			Order("id").Limit(jobBatchSize).Scan(&rows).Error; err != nil {
			return rewritten, fmt.Errorf("credentials: list %s: %w", col.table, err)
		}
		for _, r := range rows {
			if s.sealer.SealedWithPrimary(r.Enc) {
				continue
			}
			res, err := s.reseal(ctx, col, r.ID, r.Enc)
			if err != nil {
				return rewritten, err
			}
			switch res {
			case resealed:
				rewritten++
			case resealUnopened:
				skipped++
			case resealChanged:
			}
		}
		if len(rows) < jobBatchSize {
			break
		}
		last = rows[len(rows)-1].ID
	}
	if skipped > 0 {
		slog.WarnContext(ctx, "credentials: re-encryption skipped values",
			"table", col.table, "column", col.column, "skipped", skipped)
	}
	return rewritten, nil
}

type resealResult int

const (
	resealed resealResult = iota
	// resealUnopened: the value did not open, so it was left alone.
	resealUnopened
	// resealChanged: the value was rewritten by someone else meanwhile.
	resealChanged
)

// reseal re-seals one value with the primary key, if it is still old. A
// value that does not open is logged by its row's ID only.
func (s *Store) reseal(
	ctx context.Context,
	col sealedColumn,
	id, old string,
) (resealResult, error) {
	aad := col.aad(id)
	v := col.newValue()
	if err := s.sealer.Open(aad, old, v); err != nil {
		slog.WarnContext(ctx, "credentials: cannot open value to re-encrypt",
			"table", col.table, "column", col.column, "id", id)
		return resealUnopened, nil
	}
	enc, err := s.sealer.Seal(aad, v)
	if err != nil {
		return 0, fmt.Errorf("credentials: re-seal %s %s: %w", col.table, id, err)
	}
	// Only if unchanged since read, so a concurrent write is kept.
	res := s.db.WithContext(ctx).Table(col.table).
		Where("id = ? AND "+col.column+" = ?", id, old).
		UpdateColumn(col.column, enc)
	if res.Error != nil {
		return 0, fmt.Errorf("credentials: re-seal %s %s: %w", col.table, id, res.Error)
	}
	if res.RowsAffected == 0 {
		return resealChanged, nil
	}
	return resealed, nil
}
