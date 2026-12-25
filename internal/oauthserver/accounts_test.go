package oauthserver

import (
	"fmt"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
)

const (
	didA = syntax.DID("did:plc:alice")
	didB = syntax.DID("did:plc:bob")
)

// signInStart is when the tests' first sign-in happens.
var signInStart = time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC)

func didsOf(accounts []account) []syntax.DID {
	dids := []syntax.DID{}
	for _, a := range accounts {
		dids = append(dids, a.DID)
	}
	return dids
}

func TestAddAccountRenewsOnePerson(t *testing.T) {
	list := addAccount(nil, didA, signInStart)
	later := signInStart.Add(time.Hour)
	list = addAccount(list, didA, later)

	require.Equal(t, []account{{DID: didA, ExpiresAt: later.Add(12 * time.Hour)}}, list)
}

func TestAddAccountPutsTheNewestFirstAndKeepsTheRest(t *testing.T) {
	list := addAccount(nil, didA, signInStart)
	list = addAccount(list, didB, signInStart.Add(time.Minute))
	require.Equal(t, []syntax.DID{didB, didA}, didsOf(list))

	list = addAccount(list, didA, signInStart.Add(2*time.Minute))
	require.Equal(t, []syntax.DID{didA, didB}, didsOf(list))
}

func TestAddAccountDropsOldestPastFive(t *testing.T) {
	var list []account
	for i := range maxSignedIn + 1 {
		did := syntax.DID(fmt.Sprintf("did:plc:person%d", i))
		list = addAccount(list, did, signInStart.Add(time.Duration(i)*time.Minute))
	}

	require.Equal(t, []syntax.DID{
		"did:plc:person5", "did:plc:person4", "did:plc:person3",
		"did:plc:person2", "did:plc:person1",
	}, didsOf(list))
}

func TestUnexpired(t *testing.T) {
	list := addAccount(nil, didA, signInStart)
	list = addAccount(list, didB, signInStart.Add(time.Hour))

	require.Equal(t, []syntax.DID{didB, didA},
		didsOf(unexpired(list, signInStart.Add(12*time.Hour-time.Second))))
	require.Equal(t, []syntax.DID{didB},
		didsOf(unexpired(list, signInStart.Add(12*time.Hour))))
	require.Empty(t, unexpired(list, signInStart.Add(13*time.Hour)))
	require.Equal(t, []syntax.DID{didB, didA}, didsOf(list), "the list is not changed")
}

func TestRemoveAccount(t *testing.T) {
	list := addAccount(nil, didA, signInStart)
	list = addAccount(list, didB, signInStart.Add(time.Minute))

	require.Equal(t, []syntax.DID{didB}, didsOf(removeAccount(list, didA)))
	require.Equal(t, []syntax.DID{didB, didA}, didsOf(list), "the list is not changed")
}
