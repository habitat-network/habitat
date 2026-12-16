package spacepolicy

import (
	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Subject is who a [Grant] gives access to: a [UserSubject], a
// [PublicSubject], a [SpaceSubject] or a [RoleSubject].
type Subject interface{ isSubject() }

// UserSubject is one account.
type UserSubject struct{ DID syntax.DID }

// PublicSubject is anyone, signed in or not.
type PublicSubject struct{}

// SpaceSubject is everyone holding Access on Space.
type SpaceSubject struct {
	Space  habitat_syntax.SpaceURI
	Access habitat_syntax.Access
}

// RoleSubject is everyone holding Role in Group, an Atmosphere Group.
type RoleSubject struct {
	Group syntax.DID
	Role  string
}

func (UserSubject) isSubject()   {}
func (PublicSubject) isSubject() {}
func (SpaceSubject) isSubject()  {}
func (RoleSubject) isSubject()   {}

// Grant is access a space's policy gives to a subject, beside the authority,
// who holds every access to its spaces.
type Grant struct {
	Subject Subject
	Access  []habitat_syntax.Access
	// Except lists accounts the grant's write access does not reach. Only a
	// [PublicSubject] grant has exceptions: memberspace's publicWrite spares
	// the members it lists without write.
	Except []syntax.DID
}
