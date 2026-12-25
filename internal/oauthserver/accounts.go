package oauthserver

import (
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// account is one person signed in to the browser. The session holds them,
// newest sign-in first.
type account struct {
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
func addAccount(list []account, did syntax.DID, now time.Time) []account {
	added := append(
		[]account{{DID: did, ExpiresAt: now.Add(signedInLifetime)}},
		removeAccount(list, did)...,
	)
	return added[:min(len(added), maxSignedIn)]
}

// removeAccount returns list without did.
func removeAccount(list []account, did syntax.DID) []account {
	return slices.DeleteFunc(slices.Clone(list), func(a account) bool { return a.DID == did })
}

// unexpired returns those in list still signed in at now.
func unexpired(list []account, now time.Time) []account {
	return slices.DeleteFunc(slices.Clone(list), func(a account) bool {
		return !a.ExpiresAt.After(now)
	})
}

// hasAccount reports whether did is one of list.
func hasAccount(list []account, did syntax.DID) bool {
	return slices.ContainsFunc(list, func(a account) bool { return a.DID == did })
}
