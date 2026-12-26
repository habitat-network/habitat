package signin

import (
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// Account is one person signed in to the browser. The session holds them,
// newest sign-in first.
type Account struct {
	DID       syntax.DID `json:"did"`
	ExpiresAt time.Time  `json:"expiresAt"`
}

// accountsKey is the session key holding who is signed in.
const accountsKey = "accounts"

const (
	// signedInLifetime is how long a person stays signed in after they last
	// proved who they are.
	signedInLifetime = 12 * time.Hour
	// maxSignedIn is how many people one browser holds.
	maxSignedIn = 5
)

// addAccount returns list with did signed in at now: first, renewed if it was
// there, and the oldest sign-ins beyond maxSignedIn dropped.
func addAccount(list []Account, did syntax.DID, now time.Time) []Account {
	added := append(
		[]Account{{DID: did, ExpiresAt: now.Add(signedInLifetime)}},
		removeAccount(list, did)...,
	)
	return added[:min(len(added), maxSignedIn)]
}

// removeAccount returns list without did.
func removeAccount(list []Account, did syntax.DID) []Account {
	return slices.DeleteFunc(slices.Clone(list), func(a Account) bool { return a.DID == did })
}

// unexpired returns those in list still signed in at now.
func unexpired(list []Account, now time.Time) []Account {
	return slices.DeleteFunc(slices.Clone(list), func(a Account) bool {
		return !a.ExpiresAt.After(now)
	})
}

// hasAccount reports whether did is one of list.
func hasAccount(list []Account, did syntax.DID) bool {
	return slices.ContainsFunc(list, func(a Account) bool { return a.DID == did })
}
