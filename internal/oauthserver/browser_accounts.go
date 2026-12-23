package oauthserver

import (
	"context"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// browserAccount is one person signed in to one browser.
type browserAccount struct {
	Browser         BrowserID  `gorm:"column:browser_id;primaryKey"`
	DID             syntax.DID `gorm:"column:did;primaryKey;index"`
	AuthenticatedAt time.Time
	ExpiresAt       time.Time `gorm:"index"`
}

func (browserAccount) TableName() string { return "browser_accounts" }

const (
	// signedInLifetime is how long a person stays signed in after they last
	// proved who they are.
	signedInLifetime = 12 * time.Hour
	// maxSignedIn is how many people one browser holds.
	maxSignedIn = 5
)

// unvaluedLogger logs statements with placeholders in place of their values.
type unvaluedLogger struct{ logger.Interface }

// ParamsFilter implements [gorm.ParamsFilter].
func (unvaluedLogger) ParamsFilter(_ context.Context, sql string, _ ...any) (string, []any) {
	return sql, nil
}

// accountsDB is the database for browser_accounts queries. They bind the
// BrowserID, which must never be logged, and gorm otherwise logs a slow or
// failed statement with its values filled in.
func (s *store) accountsDB(ctx context.Context) *gorm.DB {
	return s.db.Session(&gorm.Session{Context: ctx, Logger: unvaluedLogger{s.db.Logger}})
}

// Times are stored and compared in UTC: SQLite compares them as text.

// putAccount signs did in to browser at now, or renews them, in one
// transaction: upsert the row, delete every expired row (any browser),
// then delete this browser's oldest rows beyond maxSignedIn.
func (s *store) putAccount(
	ctx context.Context, browser BrowserID, did syntax.DID, now time.Time,
) error {
	now = now.UTC()
	return s.accountsDB(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "browser_id"}, {Name: "did"}},
			DoUpdates: clause.AssignmentColumns([]string{"authenticated_at", "expires_at"}),
		}).Create(&browserAccount{
			Browser:         browser,
			DID:             did,
			AuthenticatedAt: now,
			ExpiresAt:       now.Add(signedInLifetime),
		}).Error; err != nil {
			return fmt.Errorf("save account: %w", err)
		}
		if err := tx.Where("expires_at <= ?", now).Delete(&browserAccount{}).Error; err != nil {
			return fmt.Errorf("delete expired accounts: %w", err)
		}
		var accounts []browserAccount
		if err := tx.Where("browser_id = ?", browser).
			Order("authenticated_at DESC").Find(&accounts).Error; err != nil {
			return fmt.Errorf("list accounts: %w", err)
		}
		if len(accounts) <= maxSignedIn {
			return nil
		}
		oldest := accounts[maxSignedIn:]
		if err := tx.Delete(&oldest).Error; err != nil {
			return fmt.Errorf("delete oldest accounts: %w", err)
		}
		return nil
	})
}

// listAccounts returns browser's unexpired rows, newest AuthenticatedAt first.
func (s *store) listAccounts(
	ctx context.Context, browser BrowserID, now time.Time,
) ([]browserAccount, error) {
	var accounts []browserAccount
	if err := s.accountsDB(ctx).
		Where("browser_id = ? AND expires_at > ?", browser, now.UTC()).
		Order("authenticated_at DESC").
		Find(&accounts).Error; err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	return accounts, nil
}

// deleteAccount signs did out of browser; did "" signs everyone out.
// It returns how many rows it removed.
func (s *store) deleteAccount(
	ctx context.Context, browser BrowserID, did syntax.DID,
) (int64, error) {
	query := s.accountsDB(ctx).Where("browser_id = ?", browser)
	if did != "" {
		query = query.Where("did = ?", did)
	}
	res := query.Delete(&browserAccount{})
	if res.Error != nil {
		return 0, fmt.Errorf("delete accounts: %w", res.Error)
	}
	return res.RowsAffected, nil
}
