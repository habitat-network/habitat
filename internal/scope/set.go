package scope

import (
	"errors"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Set is a union of granted operations.
type Set struct {
	scopes []Scope
	all    bool
}

// All is the Set that permits everything, such as a group account's own.
func All() Set { return Set{all: true} }

// NewSet is the union of scopes.
func NewSet(scopes ...Scope) Set { return Set{scopes: scopes} }

// ParseSet parses raws, granted by self. Scopes of kinds this package does
// not handle, such as atproto, are skipped; any malformed scope is an error.
func ParseSet(raws []string, self syntax.DID) (Set, error) {
	var out Set
	var errs []error
	for _, raw := range raws {
		parsed, err := Parse(raw, self)
		switch {
		case errors.Is(err, ErrUnsupported):
		case err != nil:
			errs = append(errs, err)
		default:
			out.scopes = append(out.scopes, parsed...)
		}
	}
	if len(errs) > 0 {
		return Set{}, errors.Join(errs...)
	}
	return out, nil
}

// Granted is what raws, granted by self, permit when they were already
// accepted elsewhere, such as a token's scopes or a stored role's
// permissions: a scope that does not parse grants nothing, and never widens
// to a default.
func Granted(raws []string, self syntax.DID) Set {
	var out Set
	for _, raw := range raws {
		if parsed, err := Parse(raw, self); err == nil {
			out.scopes = append(out.scopes, parsed...)
		}
	}
	return out
}

// IsAll reports whether s is [All].
func (s Set) IsAll() bool { return s.all }

// Scopes returns the operations in s. It is empty for [All].
func (s Set) Scopes() []Scope { return slices.Clone(s.scopes) }

// With returns the union of s and more.
func (s Set) With(more ...Scope) Set {
	return Set{scopes: append(slices.Clone(s.scopes), more...), all: s.all}
}

// Allows reports whether some operation in s covers want.
func (s Set) Allows(want Scope) bool {
	return s.all || slices.ContainsFunc(s.scopes, func(held Scope) bool {
		return Covers(held, want)
	})
}

// AllowsAll reports whether s covers every operation in wants, together.
// Nothing wanted is not allowed, so an unparsed scope is never covered.
func (s Set) AllowsAll(wants []Scope) bool {
	if len(wants) == 0 {
		return false
	}
	for _, want := range wants {
		if !s.Allows(want) {
			return false
		}
	}
	return true
}

// AllowsRecord checks one record operation in space. Reads ignore collection,
// and read includes read_self; writes need a concrete collection.
func (s Set) AllowsRecord(
	space habitat_syntax.SpaceURI, collection syntax.NSID, action Action,
) bool {
	want := InSpace(space, action, false)
	switch {
	case action.isRead():
	case action.IsWrite():
		want.Collection = Selector(collection.String())
		if want.Collection == Declared || want.Collection == Any {
			return false
		}
	default:
		return false
	}
	return s.Allows(want)
}

// AllowsManage checks an operation on space itself, independently of which
// records the holder may write in it.
func (s Set) AllowsManage(space habitat_syntax.SpaceURI, action Action) bool {
	return action.IsWrite() && s.Allows(InSpace(space, action, true))
}

// Read is how much of a space a credential may read.
type Read int

const (
	// ReadNone: nothing.
	ReadNone Read = iota
	// ReadSelf: only the holder's own repo.
	ReadSelf
	// ReadAll: every repo in the space.
	ReadAll
)

// ReadAccess reports how much of space s lets its holder read: read covers
// every repo and read_self only the holder's own, both regardless of
// collection.
func (s Set) ReadAccess(space habitat_syntax.SpaceURI) Read {
	switch {
	case s.AllowsRecord(space, "", ActionRead):
		return ReadAll
	case s.AllowsRecord(space, "", ActionReadSelf):
		return ReadSelf
	default:
		return ReadNone
	}
}

// Limit is what a credential may read, by space: a [Set] for an OAuth token,
// or [Unrestricted] for credentials that carry no scopes.
type Limit interface {
	ReadAccess(space habitat_syntax.SpaceURI) Read
}

// Unrestricted is the [Limit] of a credential that carries no scopes, such
// as service auth, whose reach is decided by the caller's roles alone.
type Unrestricted struct{}

// ReadAccess implements [Limit].
func (Unrestricted) ReadAccess(habitat_syntax.SpaceURI) Read { return ReadAll }

// WritesIn reports whether s permits writing some collection in space. It is
// the check to make before the records of a write are known; each record is
// still checked with [Set.AllowsRecord].
func (s Set) WritesIn(space habitat_syntax.SpaceURI) bool {
	return s.all || slices.ContainsFunc(s.scopes, func(held Scope) bool {
		granted, ok := held.(Space)
		if !ok || granted.Manage || !granted.Action.IsWrite() {
			return false
		}
		want := InSpace(space, granted.Action, false)
		want.Collection = granted.Collection
		return granted.covers(want)
	})
}
