// Package groupactor names who acts for a group.
package groupactor

import "github.com/bluesky-social/indigo/atproto/syntax"

// ClientID is an app's OAuth client ID.
type ClientID string

// InstallationID names one installation of an app on a group. Installing the
// app again after removing it makes a new one.
type InstallationID string

// Actor is who acts for a group: a [Member] or an [Installation].
type Actor interface{ isActor() }

// Member is a member acting through an app. ClientID is empty when no app is
// involved.
type Member struct {
	DID      syntax.DID
	ClientID ClientID
}

// Installation is an app acting on its own, as a group's admin approved it.
type Installation struct {
	ID       InstallationID
	ClientID ClientID
}

func (Member) isActor()       {}
func (Installation) isActor() {}
