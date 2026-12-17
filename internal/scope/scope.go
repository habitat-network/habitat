// Package scope parses and compares the OAuth permission scopes Habitat
// understands, in one vocabulary:
//
//   - space: scopes of atproto permissioned data (proposal 0016),
//     space:<type>[?authority=<did>][&skey=<key>][&collection=<nsid>...][&action=<action>...][&manage=<op>...]
//   - rpc: scopes, rpc:<method>?aud=<did#service> or rpc?lxm=<method>...&aud=...
//   - include: scopes naming an org.atgrp or network.habitat permission set
//     published with the lexicons, expanded to the space: and rpc: scopes it
//     declares
//
// A raw scope parses into one [Scope] per operation it grants. Splitting
// compound grants lets two grants together cover the actions or collections
// of one requested scope, and makes [Intersect] exact.
package scope

import (
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Scope is one operation a permission grants: a [Space], an [RPC] or a
// [Credential].
type Scope interface{ isScope() }

// Selector is one selector of a scope: a concrete value, or [Any].
type Selector string

// Any matches any value of a selector.
const Any Selector = "*"

// Declared is the collection of a write grant that names no collection: the
// collections the space type declares. It covers only itself, on the same
// space type.
const Declared Selector = ""

func (s Selector) covers(v Selector) bool { return s == v || s == Any }

// meet is the narrower of two selectors, if one covers the other.
func meet(a, b Selector) (Selector, bool) {
	switch {
	case a.covers(b):
		return b, true
	case b.covers(a):
		return a, true
	default:
		return "", false
	}
}

// Action is a record operation, or with [Space.Manage] an operation on a
// space itself.
type Action string

const (
	ActionReadSelf Action = "read_self"
	ActionRead     Action = "read"
	ActionCreate   Action = "create"
	ActionUpdate   Action = "update"
	ActionDelete   Action = "delete"
)

// recordActions is what a space: scope without an action parameter grants.
var recordActions = []Action{ActionRead, ActionCreate, ActionUpdate, ActionDelete}

// IsWrite reports whether a is create, update or delete.
func (a Action) IsWrite() bool {
	return a == ActionCreate || a == ActionUpdate || a == ActionDelete
}

func (a Action) isRead() bool { return a == ActionRead || a == ActionReadSelf }

// Space is one operation on records in, or with Manage on, the spaces it
// selects. Reads ignore collection, so a read's Collection is [Declared].
type Space struct {
	Type, Authority, Key Selector
	Collection           Selector
	Action               Action
	Manage               bool
}

// RPC is permission to call Method at service Aud.
type RPC struct {
	Method, Aud Selector
}

func (Space) isScope() {}
func (RPC) isScope()   {}

// InSpace is the operation action on records in space, or with manage on
// space itself. Set Collection for a record write.
func InSpace(space habitat_syntax.SpaceURI, action Action, manage bool) Space {
	return Space{
		Type:      Selector(space.SpaceType().String()),
		Authority: Selector(space.SpaceAuthority().String()),
		Key:       Selector(space.SpaceKey().String()),
		Action:    action,
		Manage:    manage,
	}
}

// Covers reports whether granted permits everything wanted asks for.
func Covers(granted, wanted Scope) bool {
	switch g := granted.(type) {
	case Space:
		w, ok := wanted.(Space)
		return ok && g.covers(w)
	case RPC:
		w, ok := wanted.(RPC)
		return ok && g.Method.covers(w.Method) && g.Aud.covers(w.Aud)
	case Credential:
		w, ok := wanted.(Credential)
		return ok && g.covers(w)
	default:
		return false
	}
}

func (g Space) covers(w Space) bool {
	if !g.Type.covers(w.Type) || !g.Authority.covers(w.Authority) ||
		!g.Key.covers(w.Key) || !g.Collection.covers(w.Collection) ||
		g.Manage != w.Manage {
		return false
	}
	if g.Collection == Declared && !g.Manage && g.Action.IsWrite() && g.Type != w.Type {
		// The declared collections of one space type say nothing about another.
		return false
	}
	return g.Action == w.Action || g.Action == ActionRead && w.Action == ActionReadSelf
}

// Intersect returns every operation that some scope in a and some scope in b
// both permit, without duplicates.
func Intersect(a, b []Scope) []Scope {
	seen := make(map[Scope]bool)
	var out []Scope
	for _, x := range a {
		for _, y := range b {
			if both, ok := intersect(x, y); ok && !seen[both] {
				seen[both] = true
				out = append(out, both)
			}
		}
	}
	return out
}

func intersect(a, b Scope) (Scope, bool) {
	if Covers(a, b) {
		return b, true
	}
	if Covers(b, a) {
		return a, true
	}
	var out Scope
	switch x := a.(type) {
	case Space:
		y, ok := b.(Space)
		if !ok || x.Manage != y.Manage {
			return nil, false
		}
		var oks [5]bool
		s := Space{Manage: x.Manage}
		s.Type, oks[0] = meet(x.Type, y.Type)
		s.Authority, oks[1] = meet(x.Authority, y.Authority)
		s.Key, oks[2] = meet(x.Key, y.Key)
		s.Collection, oks[3] = meet(x.Collection, y.Collection)
		switch {
		case x.Action == y.Action:
			s.Action, oks[4] = x.Action, true
		case x.Action.isRead() && y.Action.isRead():
			s.Action, oks[4] = ActionReadSelf, true
		}
		if oks != [5]bool{true, true, true, true, true} {
			return nil, false
		}
		out = s
	case RPC:
		y, ok := b.(RPC)
		if !ok {
			return nil, false
		}
		method, okMethod := meet(x.Method, y.Method)
		aud, okAud := meet(x.Aud, y.Aud)
		if !okMethod || !okAud {
			return nil, false
		}
		out = RPC{Method: method, Aud: aud}
	case Credential:
		y, ok := b.(Credential)
		if !ok || x.Action != y.Action {
			return nil, false
		}
		provider, okProvider := meet(x.Provider, y.Provider)
		connection, okConnection := meet(x.Connection, y.Connection)
		if !okProvider || !okConnection {
			return nil, false
		}
		out = Credential{Provider: provider, Action: x.Action, Connection: connection}
	default:
		return nil, false
	}
	// A meet can still fall outside one side, as with a declared-collections
	// grant on a wildcard type.
	return out, Covers(a, out) && Covers(b, out)
}
