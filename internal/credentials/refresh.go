package credentials

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
)

const (
	defaultRefreshMargin = 5 * time.Minute
	// refreshTimeout bounds a provider's Refresh call.
	refreshTimeout = 30 * time.Second
	// leaseDuration is how long a store may hold a connection's refresh
	// lease. It is twice refreshTimeout so a refresh that uses its whole
	// timeout, plus the database work around it, cannot outlive its lease.
	leaseDuration = 2 * refreshTimeout

	actionRefreshFailed = "refresh_failed"

	// Classes stored as last_refresh_error and as the refresh_failed detail.
	// They never carry provider error text, which can hold a secret.
	refreshInvalidGrant = "invalid_grant"
	refreshTimedOut     = "timeout"
	refreshCanceled     = "canceled"
	refreshTransient    = "transient"
	refreshOAuth2Prefix = "oauth2:"
	// refreshBackoff is the class of the error returned, without calling
	// the source, while a connection cools down after a failed refresh and
	// its token has expired. It is never stored.
	refreshBackoff = "backoff"

	// refreshBackoffBase is the cooldown after a first transient refresh
	// failure. Each further consecutive failure doubles it, up to
	// refreshBackoffMax.
	refreshBackoffBase = 30 * time.Second
	refreshBackoffMax  = 10 * time.Minute
)

// Variables so tests can shorten them.
var (
	// leasePollInterval is how often a store waiting on another's lease
	// re-reads the connection.
	leasePollInterval = 200 * time.Millisecond
	// leaseWaitCap bounds that wait.
	leaseWaitCap = 15 * time.Second
)

// errRefreshPending is returned when the credential has expired and another
// store's refresh neither finished nor released its lease in time.
var errRefreshPending = errors.New("credentials: credential expired and its refresh is pending")

// refreshError is a failed refresh. Its message names only the failure's
// class, never the provider's error text.
type refreshError struct {
	class string
	// cause is a context error, if the refresh ended on one.
	cause error
}

func (e *refreshError) Error() string { return "credentials: refresh failed: " + e.class }
func (e *refreshError) Unwrap() error { return e.cause }

// WithRefreshMargin sets how long before its expiry an access token is
// refreshed. The default is five minutes.
func WithRefreshMargin(d time.Duration) Option { return func(s *Store) { s.margin = d } }

// fresh loads the connection's source, first refreshing its credential if it
// expires within the margin, or if force is set. row must come from an
// access-checked lookup.
//
// After a transient refresh failure the connection cools down (see
// refreshCooldown), on every store, since the time is kept on the row: until
// then no refresh is tried, forced or not, and fresh returns the stored
// credential while it has not expired, else an error. It refreshes with the public client; a use on behalf
// of a consumer calls freshWith with that consumer's client.
//
// Refreshes are coordinated across stores sharing the database by a lease on
// the row, since a rotating refresh token can be redeemed once: a store that
// finds the lease held waits for the holder's result instead of refreshing.
func (s *Store) fresh(
	ctx context.Context,
	row connectionRow,
	force bool,
) (Provider, Source, error) {
	return s.freshWith(ctx, s.public, row, force)
}

// freshWith is fresh, with client making the refresh request.
func (s *Store) freshWith(
	ctx context.Context,
	client *http.Client,
	row connectionRow,
	force bool,
) (Provider, Source, error) {
	p, ok := s.reg.Get(ProviderID(row.Provider))
	if !ok {
		return Provider{}, Source{}, ErrUnknownProvider
	}
	r := p.Refresher
	if r == nil || row.ExpiresAt == nil || (!force && !s.due(row)) {
		return s.loadSource(ctx, row)
	}
	key := row.ID
	if force {
		key += "|force"
	}
	// The refresh is shared by every caller waiting on it, and a rotated
	// refresh token must be stored, so it does not end with the caller that
	// started it; its steps are bounded instead.
	ch := s.refreshes.DoChan(key, func() (any, error) {
		return s.refresh(context.WithoutCancel(ctx), client, r, row, force)
	})
	select {
	case <-ctx.Done():
		return Provider{}, Source{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return Provider{}, Source{}, res.Err
		}
		got, _ := res.Val.(connectionRow)
		return s.loadSource(ctx, got)
	}
}

// due reports whether row's access token expires within the margin.
func (s *Store) due(row connectionRow) bool {
	return row.ExpiresAt != nil && !row.ExpiresAt.After(s.now().Add(s.margin))
}

// refresh refreshes the credential of orig's connection under the lease and
// returns the row to use.
func (s *Store) refresh(
	ctx context.Context,
	client *http.Client,
	r Refresher,
	orig connectionRow,
	force bool,
) (connectionRow, error) {
	// settled reports whether row needs no refresh: it is fresh, or, for a
	// forced refresh, its credential has changed since the caller read it,
	// or it is cooling down after a failed refresh, in which case an expired
	// token is an error.
	settled := func(row connectionRow) (bool, error) {
		if Status(row.Status) != StatusActive {
			return true, fmt.Errorf("%w: %s", ErrDenied, denyInactive)
		}
		if force && row.CredentialEnc != orig.CredentialEnc {
			return true, nil
		}
		if s.coolingDown(row) {
			if s.expired(row) {
				return true, &refreshError{class: refreshBackoff}
			}
			return true, nil
		}
		if force {
			return false, nil
		}
		return !s.due(row), nil
	}

	base, err := s.rowByID(ctx, orig.ID)
	if err != nil {
		return connectionRow{}, err
	}
	if ok, err := settled(base); ok || err != nil {
		if err != nil {
			return connectionRow{}, err
		}
		return base, nil
	}
	token, won, err := s.takeLease(ctx, base.ID)
	if err != nil {
		return connectionRow{}, err
	}
	if !won {
		var row connectionRow
		row, token, won, err = s.awaitLease(ctx, base)
		if err != nil || !won {
			return row, err
		}
	}

	// We hold the lease. Read the row again: another store may have
	// refreshed it since, rotating the refresh token read before.
	row, err := s.rowByID(ctx, orig.ID)
	if err != nil {
		return connectionRow{}, err
	}
	if ok, err := settled(row); ok || err != nil {
		if relErr := s.releaseLease(ctx, row.ID, token); relErr != nil && err == nil {
			err = relErr
		}
		if err != nil {
			return connectionRow{}, err
		}
		return row, nil
	}
	_, src, err := s.loadSource(ctx, row)
	if err != nil {
		if relErr := s.releaseLease(ctx, row.ID, token); relErr != nil {
			return connectionRow{}, errors.Join(err, relErr)
		}
		return connectionRow{}, err
	}

	rctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	cred, refreshErr := r.Refresh(rctx, client, src)
	cancel()
	if refreshErr != nil {
		return s.refreshFailed(ctx, row, token, refreshErr)
	}
	saved, err := s.saveRefreshed(ctx, row.ID, token, cred)
	if err != nil {
		return connectionRow{}, err
	}
	cur, err := s.rowByID(ctx, row.ID)
	if err != nil {
		return connectionRow{}, err
	}
	if !saved {
		// Our lease lapsed and another store took it: its credential, not
		// ours, is the one to keep.
		return s.fallback(row, cur, refreshTransient)
	}
	return cur, nil
}

// awaitLease waits for the store holding base's lease. It returns the row to
// use and false once that store's refresh has finished, or the lease token
// and true once the lease lapsed and this attempt took it. If neither happens
// within leaseWaitCap, it returns the current row if its token has not
// expired.
func (s *Store) awaitLease(
	ctx context.Context,
	base connectionRow,
) (connectionRow, string, bool, error) {
	timeout := time.NewTimer(leaseWaitCap)
	defer timeout.Stop()
	tick := time.NewTicker(leasePollInterval)
	defer tick.Stop()
	cur := base
	for {
		select {
		case <-ctx.Done():
			return connectionRow{}, "", false, ctx.Err()
		case <-timeout.C:
			if s.expired(cur) {
				return connectionRow{}, "", false, errRefreshPending
			}
			return cur, "", false, nil
		case <-tick.C:
		}
		var err error
		cur, err = s.rowByID(ctx, base.ID)
		if err != nil {
			return connectionRow{}, "", false, err
		}
		if Status(cur.Status) != StatusActive {
			return connectionRow{}, "", false, fmt.Errorf("%w: %s", ErrDenied, denyInactive)
		}
		if cur.CredentialEnc != base.CredentialEnc || cur.RefreshFailures != base.RefreshFailures {
			// The holder's refresh finished, whether or not it succeeded.
			row, err := s.fallback(base, cur, refreshTransient)
			return row, "", false, err
		}
		if s.leaseLapsed(cur) {
			token, won, err := s.takeLease(ctx, base.ID)
			if err != nil {
				return connectionRow{}, "", false, err
			}
			if won {
				return cur, token, true, nil
			}
		}
	}
}

// fallback picks the row to use when this store could not refresh: cur if its
// credential changed since base or has not expired, else an error of class.
func (s *Store) fallback(base, cur connectionRow, class string) (connectionRow, error) {
	if cur.CredentialEnc != base.CredentialEnc || !s.expired(cur) {
		return cur, nil
	}
	return connectionRow{}, &refreshError{class: class}
}

func (s *Store) expired(row connectionRow) bool {
	return row.ExpiresAt != nil && !row.ExpiresAt.After(s.now())
}

func (s *Store) leaseLapsed(row connectionRow) bool {
	return row.LeaseUntil == nil || row.LeaseUntil.Before(s.now())
}

// coolingDown reports whether row's last refresh failed transiently too
// recently to try again.
func (s *Store) coolingDown(row connectionRow) bool {
	return row.RefreshRetryAt != nil && s.now().Before(*row.RefreshRetryAt)
}

// refreshCooldown is how long to wait before trying again after the
// failures-th consecutive transient refresh failure.
func refreshCooldown(failures int) time.Duration {
	d := refreshBackoffBase
	for i := 1; i < failures && d < refreshBackoffMax; i++ {
		d *= 2
	}
	return min(d, refreshBackoffMax)
}

func (s *Store) rowByID(ctx context.Context, id string) (connectionRow, error) {
	var row connectionRow
	if err := s.db.WithContext(ctx).Where("id = ?", id).Take(&row).Error; err != nil {
		return connectionRow{}, notFound(err)
	}
	return row, nil
}

// takeLease takes the connection's refresh lease if no one holds it, and
// returns the token naming this attempt as its owner. Each attempt has its
// own token, so an attempt whose lease was cleared (by a reconnect) and taken
// by another attempt of this same store cannot write under that one's lease.
func (s *Store) takeLease(ctx context.Context, id string) (string, bool, error) {
	now := s.now()
	token := uuid.NewString()
	res := s.db.WithContext(ctx).Model(&connectionRow{}).
		Where("id = ? AND (lease_until IS NULL OR lease_until < ?)", id, now).
		UpdateColumns(map[string]any{
			"lease_owner": token,
			"lease_until": now.Add(leaseDuration),
		})
	if res.Error != nil {
		return "", false, fmt.Errorf("credentials: take refresh lease: %w", res.Error)
	}
	if res.RowsAffected != 1 {
		return "", false, nil
	}
	return token, true, nil
}

// ownLease scopes tx to the connection while the attempt holding token holds
// its lease.
func ownLease(tx *gorm.DB, id, token string) *gorm.DB {
	return tx.Model(&connectionRow{}).Where("id = ? AND lease_owner = ?", id, token)
}

func (s *Store) releaseLease(ctx context.Context, id, token string) error {
	err := ownLease(s.db.WithContext(ctx), id, token).
		UpdateColumns(map[string]any{"lease_owner": "", "lease_until": nil}).Error
	if err != nil {
		return fmt.Errorf("credentials: release refresh lease: %w", err)
	}
	return nil
}

// saveRefreshed stores c, resets the failure counters and releases the lease,
// if the attempt holding token still holds it. It reports whether it did.
func (s *Store) saveRefreshed(
	ctx context.Context,
	id, token string,
	c Credential,
) (bool, error) {
	saved := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// This update locks the row until the transaction ends, so the lease
		// cannot change hands before the credential is stored.
		res := ownLease(tx, id, token).UpdateColumns(map[string]any{
			"lease_owner":        "",
			"lease_until":        nil,
			"refresh_failures":   0,
			"refresh_retry_at":   nil,
			"last_refresh_error": "",
		})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		saved = true
		return s.saveCredential(tx, ConnectionID(id), c)
	})
	if err != nil {
		return false, fmt.Errorf("credentials: save refreshed credential: %w", err)
	}
	return saved, nil
}

// refreshFailed records the failed refresh of row, made under the lease
// token, and returns the row to use, or the error. An error wrapping
// ErrReauthRequired marks the connection needs_reauth; any other leaves the
// old token in use while it lasts and starts a cooldown (refreshCooldown).
func (s *Store) refreshFailed(
	ctx context.Context,
	row connectionRow,
	token string,
	refreshErr error,
) (connectionRow, error) {
	class := refreshErrorClass(refreshErr)
	reauth := errors.Is(refreshErr, ErrReauthRequired)
	now := s.now()
	// row was read under the lease, so its failure count is current.
	retryAt := now.Add(refreshCooldown(row.RefreshFailures + 1))
	updates := map[string]any{
		"lease_owner":        "",
		"lease_until":        nil,
		"refresh_failures":   row.RefreshFailures + 1,
		"refresh_retry_at":   retryAt,
		"last_refresh_error": class,
		"updated_at":         now,
	}
	if reauth {
		updates["status"] = string(StatusNeedsReauth)
		updates["refresh_retry_at"] = nil
	}
	res := ownLease(s.db.WithContext(ctx), row.ID, token).UpdateColumns(updates)
	if res.Error != nil {
		return connectionRow{}, fmt.Errorf("credentials: record refresh failure: %w", res.Error)
	}
	s.record(ctx, Event{
		Org:        syntax.DID(row.OrgDID),
		Connection: ConnectionID(row.ID),
		Action:     actionRefreshFailed,
		Outcome:    outcomeError,
		Detail:     class,
	})
	if res.RowsAffected == 0 {
		// Our lease lapsed and another store took it. Its refresh, which
		// may be why ours failed, decides the connection's state.
		cur, err := s.rowByID(ctx, row.ID)
		if err != nil {
			return connectionRow{}, err
		}
		return s.fallback(row, cur, class)
	}
	if reauth {
		return connectionRow{}, fmt.Errorf("%w: %s", ErrDenied, refreshInvalidGrant)
	}
	if !s.expired(row) {
		return row, nil
	}
	e := &refreshError{class: class}
	if errors.Is(refreshErr, context.DeadlineExceeded) {
		e.cause = context.DeadlineExceeded
	} else if errors.Is(refreshErr, context.Canceled) {
		e.cause = context.Canceled
	}
	return connectionRow{}, e
}

// refreshErrorClass names err's class, free of any secret it may carry.
func refreshErrorClass(err error) string {
	var oe *OAuth2Error
	var re *oauth2.RetrieveError
	switch {
	case errors.Is(err, ErrReauthRequired):
		return refreshInvalidGrant
	case errors.Is(err, context.DeadlineExceeded):
		return refreshTimedOut
	case errors.Is(err, context.Canceled):
		return refreshCanceled
	case errors.As(err, &oe):
		return refreshOAuth2Prefix + classCode(oe.Code)
	case errors.As(err, &re):
		return refreshOAuth2Prefix + classCode(re.ErrorCode)
	default:
		return refreshTransient
	}
}

func classCode(code string) string {
	if !ValidOAuth2ErrorCode(code) {
		return "unknown"
	}
	return code
}

// OAuth2Error is a failure an OAuth 2 authorization or token endpoint
// reported. It carries only the OAuth error code, never response text, which
// can contain token values. A Refresher returns it (wrapped or not) so the
// store can record the code as the connection's last refresh error.
type OAuth2Error struct {
	// Code is an RFC 6749 section 5.2 error code, or "" if the endpoint
	// gave none or one that ValidOAuth2ErrorCode rejects.
	Code       string
	StatusCode int
}

func (e *OAuth2Error) Error() string {
	switch {
	case e.Code != "":
		return "oauth2: token endpoint error: " + e.Code
	case e.StatusCode != 0:
		return fmt.Sprintf("oauth2: token endpoint returned status %d", e.StatusCode)
	default:
		return "oauth2: token request failed"
	}
}

// ValidOAuth2ErrorCode reports whether code looks like an OAuth error code
// (RFC 6749 section 5.2), so it is safe to keep: the source chose it.
func ValidOAuth2ErrorCode(code string) bool {
	return code != "" && len(code) <= 64 && !strings.ContainsFunc(code, func(r rune) bool {
		return (r < 'a' || r > 'z') && r != '_'
	})
}
