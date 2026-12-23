package oauthserver

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/logger"

	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
)

const (
	testBrowserA = BrowserID("browser-a")
	testBrowserB = BrowserID("browser-b")

	didA = syntax.DID("did:plc:alice")
	didB = syntax.DID("did:plc:bob")
)

// signInStart is when the tests' first sign-in happens.
var signInStart = time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC)

func newAccountStore(t *testing.T) *store {
	t.Helper()
	return &store{db: dbtestutil.NewDB(t, Models())}
}

// signedInDIDs is who is listed as signed in to browser at now.
func signedInDIDs(t *testing.T, s *store, browser BrowserID, now time.Time) []syntax.DID {
	t.Helper()
	accounts, err := s.listAccounts(t.Context(), browser, now)
	require.NoError(t, err)
	return didsOf(accounts)
}

func didsOf(accounts []browserAccount) []syntax.DID {
	dids := []syntax.DID{}
	for _, a := range accounts {
		dids = append(dids, a.DID)
	}
	return dids
}

// rowCount counts every stored row, expired or not.
func rowCount(t *testing.T, s *store) int64 {
	t.Helper()
	var n int64
	require.NoError(t, s.db.Model(&browserAccount{}).Count(&n).Error)
	return n
}

func TestPutAccountUpsertsOneRowPerPerson(t *testing.T) {
	s := newAccountStore(t)
	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didA, signInStart))
	later := signInStart.Add(time.Hour)
	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didA, later))

	accounts, err := s.listAccounts(t.Context(), testBrowserA, later)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	require.Equal(t, testBrowserA, accounts[0].Browser)
	require.Equal(t, didA, accounts[0].DID)
	require.True(t, accounts[0].AuthenticatedAt.Equal(later), accounts[0].AuthenticatedAt)
	require.True(
		t, accounts[0].ExpiresAt.Equal(later.Add(12*time.Hour)), accounts[0].ExpiresAt,
	)
	require.EqualValues(t, 1, rowCount(t, s))
}

func TestPutAccountKeepsOthers(t *testing.T) {
	s := newAccountStore(t)
	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didA, signInStart))
	later := signInStart.Add(time.Minute)
	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didB, later))

	require.Equal(t, []syntax.DID{didB, didA}, signedInDIDs(t, s, testBrowserA, later))
}

func TestPutAccountDropsOldestPastFive(t *testing.T) {
	s := newAccountStore(t)
	people := []syntax.DID{
		"did:plc:one", "did:plc:two", "did:plc:three",
		"did:plc:four", "did:plc:five", "did:plc:six",
	}
	// Another browser's row is older than all of them, and stays: the limit
	// is per browser.
	require.NoError(t, s.putAccount(t.Context(), testBrowserB, didA, signInStart))
	now := signInStart
	for _, did := range people {
		now = now.Add(time.Minute)
		require.NoError(t, s.putAccount(t.Context(), testBrowserA, did, now))
	}

	require.Equal(t, []syntax.DID{
		"did:plc:six", "did:plc:five", "did:plc:four", "did:plc:three", "did:plc:two",
	}, signedInDIDs(t, s, testBrowserA, now))
	require.Equal(t, []syntax.DID{didA}, signedInDIDs(t, s, testBrowserB, now))
	require.EqualValues(t, 6, rowCount(t, s))
}

func TestPutAccountPrunesExpired(t *testing.T) {
	s := newAccountStore(t)
	require.NoError(t, s.putAccount(t.Context(), testBrowserB, didB, signInStart))
	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didA, signInStart.Add(12*time.Hour)))

	require.EqualValues(t, 1, rowCount(t, s))
}

func TestListAccountsHidesExpired(t *testing.T) {
	s := newAccountStore(t)
	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didA, signInStart))

	require.Equal(t, []syntax.DID{didA},
		signedInDIDs(t, s, testBrowserA, signInStart.Add(12*time.Hour-time.Second)))
	// Times are compared as instants, whatever zone the caller's clock is in.
	zone := time.FixedZone("east", 10*60*60)
	require.Equal(t, []syntax.DID{didA},
		signedInDIDs(t, s, testBrowserA, signInStart.Add(11*time.Hour).In(zone)))
	require.Empty(t, signedInDIDs(t, s, testBrowserA, signInStart.Add(12*time.Hour)))
	require.Empty(t, signedInDIDs(t, s, testBrowserA, signInStart.Add(13*time.Hour)))
	require.EqualValues(t, 1, rowCount(t, s), "not pruned yet")
}

func TestListAccountsIsPerBrowser(t *testing.T) {
	s := newAccountStore(t)
	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didA, signInStart))
	require.NoError(t, s.putAccount(t.Context(), testBrowserB, didB, signInStart))

	require.Equal(t, []syntax.DID{didA}, signedInDIDs(t, s, testBrowserA, signInStart))
	require.Equal(t, []syntax.DID{didB}, signedInDIDs(t, s, testBrowserB, signInStart))
}

func TestDeleteAccount(t *testing.T) {
	s := newAccountStore(t)
	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didA, signInStart))
	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didB, signInStart.Add(time.Minute)))
	require.NoError(t, s.putAccount(t.Context(), testBrowserB, didA, signInStart))
	now := signInStart.Add(time.Hour)

	n, err := s.deleteAccount(t.Context(), testBrowserA, didA)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	require.Equal(t, []syntax.DID{didB}, signedInDIDs(t, s, testBrowserA, now))
	require.Equal(t, []syntax.DID{didA}, signedInDIDs(t, s, testBrowserB, now))

	require.NoError(t, s.putAccount(t.Context(), testBrowserA, didA, now))
	n, err = s.deleteAccount(t.Context(), testBrowserA, "")
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	require.Empty(t, signedInDIDs(t, s, testBrowserA, now))
	require.Equal(t, []syntax.DID{didA}, signedInDIDs(t, s, testBrowserB, now))
}

func TestPutAccountConcurrentPeople(t *testing.T) {
	s := newAccountStore(t)
	// Repeated, since one pair of writes may not overlap.
	for range 20 {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, did := range []syntax.DID{didA, didB} {
			wg.Go(func() {
				errs[i] = s.putAccount(t.Context(), testBrowserA, did, signInStart)
			})
		}
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		require.ElementsMatch(t, []syntax.DID{didA, didB},
			signedInDIDs(t, s, testBrowserA, signInStart))
		_, err := s.deleteAccount(t.Context(), testBrowserA, "")
		require.NoError(t, err)
	}
}

// capturedLog is a gorm log writer that keeps what it was given.
type capturedLog struct{ strings.Builder }

func (l *capturedLog) Printf(format string, args ...any) {
	fmt.Fprintf(&l.Builder, format, args...)
}

// pear opens its database with gorm's default logger, which writes a slow or
// failed query with its values filled in. The BrowserID must not be in them.
func TestAccountQueriesDoNotLogTheBrowserID(t *testing.T) {
	s := newAccountStore(t)
	log := &capturedLog{}
	// Info logs every query, so this covers the slow ones too.
	s.db.Logger = logger.New(log, logger.Config{LogLevel: logger.Info})
	// Past the limit, so the delete of the oldest rows runs too.
	queries := func() []error {
		var errs []error
		for i := range maxSignedIn + 1 {
			did := syntax.DID(fmt.Sprintf("did:plc:person%d", i))
			errs = append(errs, s.putAccount(
				t.Context(), testBrowserA, did, signInStart.Add(time.Duration(i)*time.Second),
			))
		}
		_, listErr := s.listAccounts(t.Context(), testBrowserA, signInStart)
		_, deleteErr := s.deleteAccount(t.Context(), testBrowserA, "")
		return append(errs, listErr, deleteErr)
	}

	for _, err := range queries() {
		require.NoError(t, err)
	}
	require.NoError(t, s.db.Migrator().DropTable(&browserAccount{}))
	for _, err := range queries() {
		require.Error(t, err)
	}

	for _, statement := range []string{"INSERT INTO", "SELECT *", "DELETE FROM"} {
		require.Contains(t, log.String(), statement)
	}
	require.NotContains(t, log.String(), string(testBrowserA))

	// The same logger does write the values of a query that isn't kept quiet.
	require.Error(t, s.db.Where("browser_id = ?", testBrowserA).Find(&[]browserAccount{}).Error)
	require.Contains(t, log.String(), string(testBrowserA))
}
