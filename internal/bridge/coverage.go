package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// MaxCoverageRows is how many unreachable entries a connection keeps; a
	// report past it drops the new entries, not the old ones.
	MaxCoverageRows = 500
	maxCoverageName = 256
	maxCoverageText = 1024

	// Coverage passes: which kind of run last reported a row. An access sync
	// clears only the rows of its own pass, a completed full crawl the rest.
	coveragePassAccess = "access"
	coveragePassFull   = "full"
	coveragePassOther  = "other"
)

var coverageKind = regexp.MustCompile(`^[a-z-]{1,32}$`)

// urlInText matches a URL in free text: its userinfo and everything from the
// query or fragment on is dropped before storing, since either may carry a
// token.
var urlInText = regexp.MustCompile(`(https?://)(?:[^/\s@]*@)?([^\s?#]*)(?:[?#]\S*)?`)

// Unreachable is something the connection could not see: a channel the bot
// is not in, a repository the app is not installed on. An admin reads these
// to learn what the connection does not cover.
type Unreachable struct {
	Kind, Name, Reason  string
	FirstSeen, LastSeen time.Time
}

// CoverageRow is one row of bridge_coverage.
type CoverageRow struct {
	Connection ConnectionID `gorm:"primaryKey"`
	Kind       string       `gorm:"primaryKey"`
	Name       string       `gorm:"primaryKey"`
	Reason     string       `gorm:"not null;default:''"`
	// Pass is the kind of run that reported the row last (access, full or
	// other); RunID is that run: random per run, or "gen:<n>" for the full
	// crawl attempt of item generation n, which spans many job slices.
	Pass      string `gorm:"not null;default:''"`
	RunID     string `gorm:"not null;default:''"`
	FirstSeen time.Time
	LastSeen  time.Time
}

// TableName implements gorm's Tabler.
func (CoverageRow) TableName() string { return "bridge_coverage" }

// Unreachable reports that the connector could not reach something. kind is
// a short lowercase label (a-z and "-", at most 32 bytes; anything else is
// dropped), name identifies the thing (clamped to 256 bytes) and reason says
// why (clamped to 1024 bytes). Neither may carry a secret: URLs in them lose
// their userinfo, query and fragment.
//
// The entry is written now, in its own short transaction, like [Kit.Fail],
// so it survives the slices of a full crawl and a crash. It is kept until a
// run of the same kind that completes without being partial does not report
// it: a completed access sync clears the rows its own pass reported, and a
// full crawl attempt that ends whole the rest. A partial or failed run only
// upserts. A connection keeps at most [MaxCoverageRows] entries. A fenced
// kit records nothing; a write that fails otherwise marks the run partial,
// since a clear after it would delete what it failed to renew.
func (k *Kit) Unreachable(kind, name, reason string) {
	if !coverageKind.MatchString(kind) {
		slog.WarnContext(
			context.Background(),
			"bridge: unreachable entry with a bad kind dropped",
			"connection",
			k.conn.ID,
		)
		return
	}
	name = clampText(scrubURLs(name), maxCoverageName)
	reason = clampText(scrubURLs(reason), maxCoverageText)
	if name == "" {
		return
	}
	pass, runID := k.run.coverageRun()
	ctx, cancel := context.WithTimeout(context.Background(), failPersistWait)
	defer cancel()
	now := time.Now().UTC()
	err := k.write(ctx, func(tx *gorm.DB) error {
		res := tx.Model(&CoverageRow{}).
			Where("connection = ? AND kind = ? AND name = ?", k.conn.ID, kind, name).
			Updates(map[string]any{
				"reason": reason, "pass": pass, "run_id": runID, "last_seen": now,
			})
		if res.Error != nil || res.RowsAffected > 0 {
			return res.Error
		}
		var n int64
		err := tx.Model(&CoverageRow{}).Where("connection = ?", k.conn.ID).Count(&n).Error
		if err != nil {
			return err
		}
		if n >= MaxCoverageRows {
			slog.WarnContext(ctx, "bridge: unreachable entries over the limit, entry dropped",
				"connection", k.conn.ID, "kind", kind)
			return nil
		}
		return tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "connection"}, {Name: "kind"}, {Name: "name"}},
			DoUpdates: clause.Assignments(map[string]any{
				"reason": reason, "pass": pass, "run_id": runID, "last_seen": now,
			}),
		}).Create(&CoverageRow{
			Connection: k.conn.ID, Kind: kind, Name: name, Reason: reason,
			Pass: pass, RunID: runID, FirstSeen: now, LastSeen: now,
		}).Error
	})
	if err != nil && !errors.Is(err, ErrFenced) {
		k.MarkPartial()
		slog.WarnContext(ctx, "bridge: recording unreachable", "connection", k.conn.ID,
			"kind", kind, "err", err)
	}
}

// coverageRun returns who a run's entries are recorded as reported by.
func (s *runState) coverageRun() (pass, runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.coverageID == "" {
		s.coveragePass, s.coverageID = coveragePassOther, newRunID()
	}
	return s.coveragePass, s.coverageID
}

// setCoverageRun sets the pass and run id of the run's entries. A kit that
// never calls it reports as a random run of the "other" pass.
func (s *runState) setCoverageRun(pass, runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.coveragePass, s.coverageID = pass, runID
}

func newRunID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// fullRunID names a full crawl attempt: every slice of it, whichever job run
// it is, reports under the id of the item generation the attempt is in.
func fullRunID(gen int64) string { return fmt.Sprintf("gen:%d", gen) }

// clearCoverage deletes the connection's rows that a completed, whole run did
// not report, in tx (which holds the fence). An access sync clears the rows
// of the access pass; a full crawl attempt, those of every other pass.
func clearCoverage(tx *gorm.DB, conn ConnectionID, pass, runID string) error {
	q := tx.Where("connection = ? AND run_id <> ?", conn, runID)
	if pass == coveragePassAccess {
		q = q.Where("pass = ?", coveragePassAccess)
	} else {
		q = q.Where("pass <> ?", coveragePassAccess)
	}
	if err := q.Delete(&CoverageRow{}).Error; err != nil {
		return fmt.Errorf("clear coverage: %w", err)
	}
	return nil
}

// Coverage returns what the connection could not reach, by kind then name.
// It is the admin read: a connection that is removed, or does not exist, is
// [ErrConnectionNotFound]. The host has no notion of a caller; whatever
// exposes this to admins must first resolve id from the caller's own group.
func (h *Host) Coverage(ctx context.Context, id ConnectionID) ([]Unreachable, error) {
	conn, err := h.deps.Store.GetConnection(ctx, id)
	if err != nil {
		return nil, err
	}
	if removed(conn) {
		return nil, ErrConnectionNotFound
	}
	var rows []CoverageRow
	err = h.deps.DB.WithContext(ctx).Where("connection = ?", id).
		Order("kind, name").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list coverage: %w", err)
	}
	out := make([]Unreachable, len(rows))
	for i, r := range rows {
		out[i] = Unreachable{
			Kind: r.Kind, Name: r.Name, Reason: r.Reason,
			FirstSeen: r.FirstSeen, LastSeen: r.LastSeen,
		}
	}
	return out, nil
}

func scrubURLs(s string) string { return urlInText.ReplaceAllString(s, "$1$2") }

// clampText cuts s to at most n bytes without splitting a character.
func clampText(s string, n int) string {
	if len(s) <= n {
		return strings.ToValidUTF8(s, "")
	}
	s = s[:n]
	for !utf8.ValidString(s) && s != "" {
		s = s[:len(s)-1]
	}
	return s
}
