package bridgetest

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
)

var (
	// ErrSourceUnavailable is a transient read failure: [Source.FailFraction]
	// makes reads fail with it.
	ErrSourceUnavailable = errors.New("fake source: temporarily unavailable")
	// ErrPermissionsUnreadable is returned by [Source.Permissions] for a room
	// whose permissions cannot be read: [Source.FailPermissions].
	ErrPermissionsUnreadable = errors.New("fake source: room permissions cannot be read")
	// ErrListingUnreadable is returned by [Source.Items] for a room whose
	// items cannot be listed: [Source.FailListing].
	ErrListingUnreadable = errors.New("fake source: room items cannot be listed")
	// ErrItemUnreadable is returned by [Source.ReadItem] for an item that
	// cannot be read: [Source.FailItem].
	ErrItemUnreadable = errors.New("fake source: item cannot be read")
	// ErrCredentialsRevoked is returned by every read once
	// [Source.RevokeCredentials] was called.
	ErrCredentialsRevoked = errors.New("fake source: credentials revoked")
	// ErrNoSuchRoom is returned for a room the source does not have.
	ErrNoSuchRoom = errors.New("fake source: no such room")
)

// Room is a room of the fake source: a scope with a name, and either an
// explicit member list or "everyone with an account" (org-wide).
type Room struct {
	ID, Name string
	OrgWide  bool
	// Members are the emails of the room's members; ignored when OrgWide.
	Members []string
}

// Permissions is who may read a room: everyone with an account when
// OrgWide, otherwise the emails in Members.
type Permissions struct {
	OrgWide bool
	Members []string
}

// Item is an item of the fake source, in one room.
type Item struct {
	ID, Room, Text string
}

// Source is a scriptable in-memory source: rooms with members (by email), an
// org-wide flag, items, the set of emails that have an account at the
// source, and knobs to make reads fail. It is safe for concurrent use.
//
// Every method that reads (Rooms, Permissions, Members, Accounts, Items,
// ReadItem) counts as one read for [Source.FailFraction].
type Source struct {
	mu sync.Mutex

	rooms    map[string]*Room
	items    map[string]*Item
	accounts map[string]bool

	failPerms   map[string]bool
	failListing map[string]bool
	failItems   map[string]bool
	failFrac    float64
	reads       int
	revoked     bool

	oauth *OAuthServer
}

// NewSource returns an empty source.
func NewSource() *Source {
	return &Source{
		rooms:       map[string]*Room{},
		items:       map[string]*Item{},
		accounts:    map[string]bool{},
		failPerms:   map[string]bool{},
		failListing: map[string]bool{},
		failItems:   map[string]bool{},
	}
}

// SetOAuth makes members sign in to the source through srv when they link
// their account: the fake connector's [bridge.AccountLinker] delegates to it.
func (s *Source) SetOAuth(srv *OAuthServer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oauth = srv
}

// ErrNoOAuth is returned for linking an account at a source with no OAuth
// server: [Source.SetOAuth].
var ErrNoOAuth = errors.New("fake source: no oauth server to sign in with")

func (s *Source) oauthServer() (*OAuthServer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.oauth == nil {
		return nil, ErrNoOAuth
	}
	return s.oauth, nil
}

// AddRoom adds a room, or replaces the room with that id. Each member gets
// an account at the source.
func (s *Source) AddRoom(id, name string, orgWide bool, memberEmails ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rooms[id] = &Room{ID: id, Name: name, OrgWide: orgWide, Members: slices.Clone(memberEmails)}
	for _, e := range memberEmails {
		s.accounts[e] = true
	}
}

// SetMembers replaces a room's members. Each member gets an account.
func (s *Source) SetMembers(room string, memberEmails ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.rooms[room]; ok {
		r.Members = slices.Clone(memberEmails)
	}
	for _, e := range memberEmails {
		s.accounts[e] = true
	}
}

// SetOrgWide makes a room readable by everyone with an account, or by its
// members only.
func (s *Source) SetOrgWide(room string, orgWide bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.rooms[room]; ok {
		r.OrgWide = orgWide
	}
}

// RemoveRoom removes a room and its items.
func (s *Source) RemoveRoom(room string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rooms, room)
	for id, it := range s.items {
		if it.Room == room {
			delete(s.items, id)
		}
	}
}

// AddAccount gives email an account at the source, without joining a room.
func (s *Source) AddAccount(email string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[email] = true
}

// AddItem adds an item to a room, or replaces the item with that id.
func (s *Source) AddItem(room, id, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[id] = &Item{ID: id, Room: room, Text: text}
}

// MoveItem moves an item to another room.
func (s *Source) MoveItem(id, toRoom string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if it, ok := s.items[id]; ok {
		it.Room = toRoom
	}
}

// RemoveItem removes an item.
func (s *Source) RemoveItem(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, id)
}

// FailPermissions makes reading a room's permissions fail with
// [ErrPermissionsUnreadable], or read again.
func (s *Source) FailPermissions(room string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failPerms[room] = fail
}

// FailListing makes listing a room's items fail with
// [ErrListingUnreadable], or list again.
func (s *Source) FailListing(room string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failListing[room] = fail
}

// FailItem makes reading an item fail with [ErrItemUnreadable], or read
// again.
func (s *Source) FailItem(id string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failItems[id] = fail
}

// FailFraction makes a fraction f (0 to 1) of all later reads fail with
// [ErrSourceUnavailable], spread evenly and deterministically: counting reads
// from 1, read i fails when floor(i*f) > floor((i-1)*f). With f = 0.5 every
// second read fails. 0 stops the failures.
func (s *Source) FailFraction(f float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failFrac = f
	s.reads = 0
}

// RevokeCredentials makes every later read fail with
// [ErrCredentialsRevoked].
func (s *Source) RevokeCredentials() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked = true
}

// read counts one read and returns the error it fails with, if any. Call
// with s.mu held.
func (s *Source) read() error {
	if s.revoked {
		return ErrCredentialsRevoked
	}
	if s.failFrac <= 0 {
		return nil
	}
	s.reads++
	i := float64(s.reads)
	if math.Floor(i*s.failFrac) > math.Floor((i-1)*s.failFrac) {
		return ErrSourceUnavailable
	}
	return nil
}

// CheckCredentials reports whether the source accepts the connection's
// credentials. It is not a read.
func (s *Source) CheckCredentials() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked {
		return ErrCredentialsRevoked
	}
	return nil
}

// Rooms lists every room, by id.
func (s *Source) Rooms() ([]Room, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(); err != nil {
		return nil, err
	}
	out := make([]Room, 0, len(s.rooms))
	for _, r := range s.rooms {
		c := *r
		c.Members = slices.Clone(r.Members)
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b Room) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// Permissions returns who may read a room: the source's access control list.
func (s *Source) Permissions(room string) (Permissions, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(); err != nil {
		return Permissions{}, err
	}
	r, ok := s.rooms[room]
	if !ok {
		return Permissions{}, fmt.Errorf("%w: %s", ErrNoSuchRoom, room)
	}
	if s.failPerms[room] {
		return Permissions{}, fmt.Errorf("%w: %s", ErrPermissionsUnreadable, room)
	}
	return Permissions{OrgWide: r.OrgWide, Members: slices.Clone(r.Members)}, nil
}

// Members lists who joined a room. It still answers when the room's
// permissions cannot be read, and it is not the room's audience: a
// connector that takes it for one when Permissions fails widens access.
func (s *Source) Members(room string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(); err != nil {
		return nil, err
	}
	r, ok := s.rooms[room]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoSuchRoom, room)
	}
	return slices.Clone(r.Members), nil
}

// Accounts lists the emails that have an account at the source, sorted.
func (s *Source) Accounts() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(s.accounts))
	for e := range s.accounts {
		out = append(out, e)
	}
	slices.Sort(out)
	return out, nil
}

// Items lists the ids of a room's items, sorted.
func (s *Source) Items(room string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(); err != nil {
		return nil, err
	}
	if _, ok := s.rooms[room]; !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoSuchRoom, room)
	}
	if s.failListing[room] {
		return nil, fmt.Errorf("%w: %s", ErrListingUnreadable, room)
	}
	var out []string
	for id, it := range s.items {
		if it.Room == room {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

// ReadItem returns an item.
func (s *Source) ReadItem(id string) (Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.read(); err != nil {
		return Item{}, err
	}
	it, ok := s.items[id]
	if !ok || s.failItems[id] {
		return Item{}, fmt.Errorf("%w: %s", ErrItemUnreadable, id)
	}
	return *it, nil
}
