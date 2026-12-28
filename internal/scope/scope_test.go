package scope

import (
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	group = syntax.DID("did:plc:group")
	alice = syntax.DID("did:plc:alice")
	org   = syntax.DID("did:web:org.example")
)

func spaceURI(owner syntax.DID, typ, key string) habitat_syntax.SpaceURI {
	return habitat_syntax.ConstructSpaceURI(owner, syntax.NSID(typ), habitat_syntax.SpaceKey(key))
}

func mustParse(t *testing.T, raw string, self syntax.DID) []Scope {
	t.Helper()
	parsed, err := Parse(raw, self)
	require.NoError(t, err, raw)
	return parsed
}

func TestScopeParse(t *testing.T) {
	_, err := Parse("atproto", alice)
	require.ErrorIs(t, err, ErrUnsupported)

	// A type without a bundled declaration keeps "its declared collections".
	forum := Space{Type: "com.example.forum", Authority: Selector(alice), Key: Any}
	var want []Scope
	for _, action := range []Action{ActionRead, ActionCreate, ActionUpdate, ActionDelete} {
		grant := forum
		grant.Action = action
		want = append(want, grant)
	}
	require.ElementsMatch(t, want, mustParse(t, "space:com.example.forum", alice))

	require.ElementsMatch(t, []Scope{
		Space{Type: Any, Authority: Selector(alice), Key: Any, Action: ActionReadSelf},
	}, mustParse(t, "space:*?authority=self&action=read_self", alice))

	require.ElementsMatch(t, []Scope{
		RPC{Method: "org.atgrp.leaveGroup", Aud: "did:web:example.com#svc"},
		RPC{Method: "org.atgrp.requestJoin", Aud: "did:web:example.com#svc"},
	}, mustParse(t,
		"rpc?lxm=org.atgrp.leaveGroup&lxm=org.atgrp.requestJoin&aud=did:web:example.com%23svc",
		alice))

	_, err = Parse("org:*", alice)
	require.ErrorIs(t, err, ErrUnsupported)

	for _, bad := range []string{
		"",
		"space:not an nsid",
		"space:*?authority=nope",
		"space:*?action=write",
		"space:org.atgrp.members?action=%not",
		"space:org.atgrp.members?action=read-self",
		"space:org.atgrp.members?authority=*&authority=self",
		"space:org.atgrp.members?manage=reset",
		"space:org.atgrp.members?collections=",
		"include:org.atgrp.authManageAdmin?aud=invalid",
		"include:org.atgrp.unknown",
		"rpc:*?aud=*",
		"rpc:org.atgrp.leaveGroup?aud=did:web:example.com",
	} {
		_, err := Parse(bad, alice)
		require.ErrorIs(t, err, ErrMalformed, bad)
	}
}

func TestScopeParseSet(t *testing.T) {
	set, err := ParseSet([]string{"atproto", "transition:generic", "space:*?action=read"}, alice)
	require.NoError(t, err)
	require.Len(t, set.Scopes(), 1)

	_, err = ParseSet([]string{"space:*?action=read", "space:*?action=bogus"}, alice)
	require.ErrorIs(t, err, ErrMalformed)
}

func TestScopeSetAllows(t *testing.T) {
	meta := spaceURI(group, "org.atgrp.meta", "self")
	externalMeta := spaceURI("did:plc:other", "org.atgrp.meta", "self")
	members := spaceURI(group, "org.atgrp.members", "self")
	inbox := spaceURI("did:plc:other", "org.atgrp.inbox", "self")
	cases := []struct {
		name   string
		scopes []string
		allows func(Set) bool
		want   bool
	}{
		{
			"published permission set permits role update",
			[]string{"include:org.atgrp.authManageAdmin"},
			func(s Set) bool { return s.AllowsRecord(members, "org.atgrp.role", ActionUpdate) },
			true,
		},
		{
			"published permission set preserves inbox read_self",
			[]string{"include:org.atgrp.authManageMembers"},
			func(s Set) bool {
				return s.AllowsRecord(inbox, "", ActionReadSelf) &&
					!s.AllowsRecord(inbox, "", ActionRead)
			},
			true,
		},
		{
			"read ignores collection and implies read_self",
			[]string{"space:org.atgrp.meta?collection=org.atgrp.about&action=read"},
			func(s Set) bool { return s.AllowsRecord(meta, "org.atgrp.config", ActionReadSelf) },
			true,
		},
		{
			"read_self does not permit reading all",
			[]string{"space:org.atgrp.meta?action=read_self"},
			func(s Set) bool { return s.AllowsRecord(meta, "", ActionRead) },
			false,
		},
		{
			"implicit authority means self",
			[]string{"space:org.atgrp.meta"},
			func(s Set) bool {
				return s.AllowsRecord(externalMeta, "org.atgrp.about", ActionUpdate)
			},
			false,
		},
		{
			"wildcard type without a collection does not grant writes",
			[]string{"space:*?manage=update"},
			func(s Set) bool { return s.AllowsRecord(meta, "org.atgrp.about", ActionUpdate) },
			false,
		},
		{
			"omitted collection finds the declared collection",
			[]string{"space:org.atgrp.meta"},
			func(s Set) bool { return s.AllowsRecord(meta, "org.atgrp.about", ActionUpdate) },
			true,
		},
		{
			"grant's namespace does not authorize undeclared collections",
			[]string{"space:org.atgrp.meta"},
			func(s Set) bool { return s.AllowsRecord(meta, "org.atgrp.role", ActionUpdate) },
			false,
		},
		{
			"undeclared type grants no concrete writes",
			[]string{"space:com.example.forum"},
			func(s Set) bool {
				forum := spaceURI(group, "com.example.forum", "main")
				return s.AllowsRecord(forum, "com.example.post", ActionCreate)
			},
			false,
		},
		{
			"space management does not follow record write access",
			[]string{"space:*?collection=*"},
			func(s Set) bool { return s.AllowsManage(meta, ActionUpdate) },
			false,
		},
		{
			"unions cover separate parts of a required permission",
			[]string{
				"space:org.atgrp.members?collection=org.atgrp.role&action=create",
				"space:org.atgrp.members?collection=org.atgrp.role&action=update",
			},
			func(s Set) bool {
				return s.AllowsAll(mustParse(t,
					"space:org.atgrp.members?collection=org.atgrp.role&action=create&action=update",
					group))
			},
			true,
		},
		{
			"concrete scope cannot delegate a wildcard",
			[]string{"space:org.atgrp.members?skey=self&collection=org.atgrp.role&action=update"},
			func(s Set) bool {
				return s.AllowsAll(mustParse(t,
					"space:org.atgrp.members?collection=org.atgrp.role&action=update", group))
			},
			false,
		},
		{
			"compound rpc covers a named audience",
			[]string{"rpc?lxm=*&aud=did:web:example.com%23svc_groups"},
			func(s Set) bool {
				return s.Allows(RPC{
					Method: "org.atgrp.listJoinRequests", Aud: "did:web:example.com#svc_groups",
				}) &&
					!s.Allows(RPC{Method: "org.atgrp.listJoinRequests", Aud: Any}) &&
					!s.Allows(RPC{
						Method: "org.atgrp.listJoinRequests",
						Aud:    "did:web:other.example.com#svc_groups",
					})
			},
			true,
		},
		{
			"malformed scopes never expand to defaults",
			[]string{
				"space:org.atgrp.members?action=%not",
				"space:org.atgrp.members?manage=reset",
				"include:org.atgrp.authManageAdmin?aud=invalid",
			},
			func(s Set) bool { return s.AllowsRecord(members, "org.atgrp.role", ActionUpdate) },
			false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, c.allows(Granted(c.scopes, group)))
		})
	}
}

func TestScopeReadAccess(t *testing.T) {
	forum := spaceURI(org, "com.example.forum", "main")
	mine := spaceURI(alice, "com.example.forum", "main")
	notes := spaceURI(org, "com.example.notes", "main")
	cases := []struct {
		name   string
		scopes []string
		space  habitat_syntax.SpaceURI
		want   Read
	}{
		{"no space scopes", []string{"atproto", "transition:generic"}, forum, ReadNone},
		{"any authority read", []string{"space:*?authority=*&action=read"}, forum, ReadAll},
		{"default authority is self", []string{"space:com.example.forum"}, forum, ReadNone},
		{"default authority covers own", []string{"space:com.example.forum"}, mine, ReadAll},
		{"named authority", []string{"space:*?authority=" + org.String()}, notes, ReadAll},
		{"type mismatch", []string{"space:com.example.forum?authority=*"}, notes, ReadNone},
		{"skey mismatch", []string{"space:*?authority=*&skey=other"}, forum, ReadNone},
		{"read_self", []string{"space:*?authority=*&action=read_self"}, forum, ReadSelf},
		{
			"writes only",
			[]string{"space:*?authority=*&collection=*&action=create"},
			forum,
			ReadNone,
		},
		{"read wins over read_self", []string{
			"space:*?authority=*&action=read_self",
			"space:com.example.forum?authority=*&action=read",
		}, forum, ReadAll},
		{"malformed grants nothing", []string{"space:*?authority=*&action=bogus"}, forum, ReadNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, Granted(c.scopes, alice).ReadAccess(c.space))
		})
	}
}

func TestScopeCoversNarrowedSessionScopes(t *testing.T) {
	write := Granted(
		[]string{"space:*?authority=*&collection=*&manage=create&manage=update&manage=delete"}, org)
	read := Granted([]string{"space:*?authority=*&action=read"}, org)

	// The narrowed scopes an org.atgrp group session is issued are all within
	// the app's requested write grant.
	for _, narrowed := range []string{
		"space:*?action=create&collection=%2A&manage=create&manage=update&manage=delete",
		"space:*?action=read&manage=create&manage=update&manage=delete",
		"space:org.atgrp.inbox?action=create&authority=%2A&collection=org.atgrp.invite&skey=self",
		"space:org.atgrp.inbox?action=read_self&authority=%2A&skey=self",
		"space:org.atgrp.members?action=update&collection=org.atgrp.membership&manage=create&skey=self",
	} {
		require.True(t, write.AllowsAll(mustParse(t, narrowed, org)), narrowed)
	}
	require.True(t, read.AllowsAll(
		mustParse(t, "space:org.atgrp.inbox?action=read_self&authority=%2A", org)))

	for _, wider := range []string{
		"space:*?authority=*&action=create&collection=*",
		"space:*?authority=*&action=read&manage=create",
	} {
		require.False(t, read.AllowsAll(mustParse(t, wider, org)), wider)
	}
	// A grant on self's spaces doesn't reach another authority's.
	require.False(t, Granted([]string{"space:*?action=read"}, org).AllowsAll(
		mustParse(t, "space:*?authority=did:web:other.example&action=read", org)))
	// Writes are bounded by collection.
	invites := Granted([]string{"space:org.atgrp.inbox?collection=org.atgrp.invite"}, org)
	require.False(t, invites.AllowsAll(mustParse(t,
		"space:org.atgrp.inbox?action=create&collection=org.atgrp.membership", org)))
	require.False(t, invites.AllowsAll(
		mustParse(t, "space:*?action=create&collection=org.atgrp.invite", org)))
	// Declared collections of one type are not another type's.
	forum := Granted([]string{"space:com.example.forum?action=create"}, org)
	require.True(t, forum.AllowsAll(mustParse(t, "space:com.example.forum?action=create", org)))
	require.False(t, forum.AllowsAll(mustParse(t, "space:com.example.notes?action=create", org)))
	require.False(t, Granted([]string{"space:*?action=create&collection=com.example.post"}, org).
		AllowsAll(mustParse(t, "space:com.example.forum?action=create", org)))
	require.True(t, write.AllowsAll(mustParse(t, "space:com.example.forum?action=create", org)))
}

func TestScopeIntersectNarrowsBothSides(t *testing.T) {
	held := mustParse(t, "space:org.atgrp.meta?collection=*&action=update", group)
	wanted := mustParse(t, "space:*?skey=self&collection=org.atgrp.about&action=update", group)

	both := Intersect(held, wanted)
	scopes := Format(both, group)
	require.Equal(t,
		[]string{"space:org.atgrp.meta?action=update&collection=org.atgrp.about&skey=self"},
		scopes)
	result := Granted(scopes, group)
	meta := spaceURI(group, "org.atgrp.meta", "self")
	require.True(t, result.AllowsRecord(meta, "org.atgrp.about", ActionUpdate))
	require.False(t, result.AllowsRecord(meta, "org.atgrp.about", ActionCreate))
	require.False(t, result.AllowsRecord(meta, "org.atgrp.config", ActionUpdate))
}

func TestScopeIntersectReads(t *testing.T) {
	read := mustParse(t, "space:*?authority=*&action=read", group)
	readSelf := mustParse(t, "space:org.atgrp.inbox?action=read_self", group)
	require.Equal(t, readSelf, Intersect(read, readSelf))
	require.Empty(t, Intersect(read, mustParse(t, "rpc:org.atgrp.leaveGroup?aud=*", group)))
	// A declared-collections grant on a wildcard type is not narrowed into a
	// concrete type's declared collections.
	require.Empty(t, Intersect(
		[]Scope{Space{Type: Any, Authority: Any, Key: Any, Action: ActionCreate}},
		mustParse(t, "space:com.example.forum?authority=*&action=create", group)))
}

func TestScopeFormatDoesNotManufactureRead(t *testing.T) {
	space := spaceURI(group, "org.atgrp.members", "self")
	manage := InSpace(space, ActionUpdate, true)
	require.Empty(t, Format([]Scope{manage}, group))
	readSelf := InSpace(space, ActionReadSelf, false)
	result := Granted(Format([]Scope{manage, readSelf}, group), group)
	require.True(t, result.AllowsManage(space, ActionUpdate))
	require.True(t, result.AllowsRecord(space, "", ActionReadSelf))
	require.False(t, result.AllowsRecord(space, "", ActionRead))
}

// The space: and rpc: cases of group-host's reads_a_scope_as_covered_by_those_held
// (external/group-host, crates/group-host/tests/members.rs).
func TestScopeCoversLikeGroupHost(t *testing.T) {
	const riders = syntax.DID("did:plc:riders")
	held := Granted([]string{
		"space:com.example.calendar?skey=rides&collection=com.example.event",
		"space:*?manage=create",
		"rpc:com.example.thing?aud=did:web:example.com%23svc",
		"rpc:*?aud=did:web:example.com%23svc",
	}, riders)
	covers := func(raw string) bool {
		wanted, err := Parse(raw, riders)
		return err == nil && held.AllowsAll(wanted)
	}
	for _, yes := range []string{
		"space:com.example.calendar?skey=rides&collection=com.example.event&action=create",
		"space:com.example.calendar?skey=rides&action=read",
		"space?spaceType=com.example.calendar&skey=rides&collection=com.example.event",
		"rpc:com.example.other?aud=did:web:example.com%23svc",
		"rpc?lxm=com.example.thing&lxm=com.example.other&aud=did:web:example.com%23svc",
	} {
		require.True(t, covers(yes), yes)
	}
	for _, no := range []string{
		"space:com.example.calendar?collection=com.example.event",
		"space:com.example.calendar?skey=rides&collection=com.example.other",
		"space:com.example.calendar?skey=rides&authority=*&collection=com.example.event",
		"space?skey=rides",
		"space:*?manage=delete",
		// group-host reads a scope that manages spaces as managing only. By
		// the proposal's defaults it also grants writes to the type's
		// declared collections ("space:com.atmoboards.forum?authority=*&
		// manage=update&manage=delete ... with full read/write access"),
		// which space:*?manage=create, with no collection, does not hold.
		"space:com.example.thing?manage=create",
		"rpc:com.example.thing?aud=did:web:other.example%23svc",
		"rpc:*?aud=*",
		"transition:generic",
	} {
		require.False(t, covers(no), no)
	}
	// What space:*?manage=create does hold, by the proposal's defaults: read
	// on the group's own spaces, and creating them.
	require.True(t, covers("space:com.example.thing?action=read&manage=create"))
}

func TestScopeWritesIn(t *testing.T) {
	forum := spaceURI(org, "com.example.forum", "main")
	mine := spaceURI(alice, "com.example.forum", "main")
	cases := []struct {
		name   string
		scopes []string
		space  habitat_syntax.SpaceURI
		want   bool
	}{
		{"no space scopes", []string{"atproto"}, forum, false},
		{"read only", []string{"space:*?authority=*&action=read"}, forum, false},
		{"manage only", []string{"space:*?authority=*&action=read&manage=update"}, forum, false},
		{"one collection", []string{
			"space:com.example.forum?authority=*&collection=com.example.post&action=create",
		}, forum, true},
		{"any collection", []string{"space:*?authority=*&collection=*&action=delete"}, forum, true},
		{
			"declared collections of the type",
			[]string{"space:com.example.forum?authority=*"},
			forum,
			true,
		},
		{"wildcard type without collections", []string{"space:*?authority=*"}, forum, false},
		{
			"another type",
			[]string{"space:com.example.notes?authority=*&collection=*"},
			forum,
			false,
		},
		{"another authority", []string{"space:com.example.forum?collection=*"}, forum, false},
		{"own authority", []string{"space:com.example.forum?collection=*"}, mine, true},
		{"another key", []string{"space:*?authority=*&skey=other&collection=*"}, forum, false},
		{"rpc", []string{"rpc:com.example.post?aud=*"}, forum, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, Granted(c.scopes, alice).WritesIn(c.space))
		})
	}
	require.True(t, All().WritesIn(forum))
}

func TestScopeHabitatPermissionSets(t *testing.T) {
	doc := spaceURI(group, "network.habitat.docs", "d1")
	drop := spaceURI(group, "network.habitat.drop", "f1")
	comments := spaceURI(group, "network.habitat.docs.comments", "d1")

	groupSet := Granted([]string{"include:network.habitat.authGroup"}, group)
	require.True(t, groupSet.AllowsRecord(drop, "network.habitat.drop.file", ActionCreate))
	require.True(t, groupSet.AllowsRecord(doc, "network.habitat.docs.markdown", ActionUpdate))
	require.True(t, groupSet.AllowsManage(drop, ActionCreate))
	require.True(t, groupSet.Allows(RPC{Method: "network.habitat.mcp.listServers", Aud: Any}))
	require.False(t, groupSet.AllowsRecord(doc, "network.habitat.drop.file", ActionCreate))

	member := Granted([]string{"include:network.habitat.authMember"}, alice)
	require.True(t, member.AllowsRecord(comments, "network.habitat.docs.comment", ActionCreate))
	require.True(t, member.AllowsRecord(doc, "network.habitat.docs.crdt", ActionUpdate))
	listRelations := RPC{Method: "network.habitat.relationship.listRelations", Aud: Any}
	require.True(t, member.Allows(listRelations))
	require.False(t, member.AllowsRecord(doc, "network.habitat.docs.markdown", ActionUpdate))
	require.False(t, member.AllowsRecord(drop, "network.habitat.drop.file", ActionCreate))
	require.False(t, member.AllowsManage(doc, ActionCreate))
}

// The app calls these through the member's PDS, which signs only for methods
// that the member's session holds.
func TestScopeMemberSetCallsConnectors(t *testing.T) {
	const service = Selector("did:web:connectors.habitat.network#habitat_connectors")
	member := Granted([]string{"include:network.habitat.authMember"}, alice)
	groupSet := Granted([]string{"include:network.habitat.authGroup"}, group)
	for _, method := range []Selector{
		"getConnector",
		"gong.getStatus",
		"gong.setSince",
		"linkUsers",
		"list",
		"notion.getStatus",
		"refreshConnections",
		"salesforce.getOwnStatus",
		"salesforce.getStatus",
		"salesforce.setObjects",
		"salesforce.setOrg",
		"startSetup",
		"stop",
		"sync",
	} {
		lxm := "network.habitat.connector." + method
		// For any audience, as Habitat may be hosted elsewhere.
		require.Contains(t, member.Scopes(), Scope(RPC{Method: lxm, Aud: Any}), lxm)
		require.True(t, member.Allows(RPC{Method: lxm, Aud: service}), lxm)
		// These are for a person: the connectors refuse the group itself.
		require.False(t, groupSet.Allows(RPC{Method: lxm, Aud: service}), lxm)
	}
}

func TestScopeGroupSetGrantsNothingOfConnectors(t *testing.T) {
	granted := Granted([]string{"include:network.habitat.authGroup"}, group).Scopes()
	require.NotEmpty(t, granted)
	for _, s := range granted {
		space, ok := s.(Space)
		if !ok {
			continue
		}
		require.NotContains(t, string(space.Type), "network.habitat.connector")
		require.NotContains(t, string(space.Collection), "network.habitat.connector")
	}
}

func TestScopeConnectorSetsStayInTheirNamespace(t *testing.T) {
	for _, id := range []string{
		"slack", "github", "drive", "notion", "gong", "salesforce", "reference",
	} {
		prefix := "network.habitat.connector." + id + "."
		granted := Granted([]string{"include:" + prefix + "auth"}, group).Scopes()
		require.NotEmpty(t, granted, id)
		for _, s := range granted {
			space, ok := s.(Space)
			require.True(t, ok, "%s: %v", id, s)
			require.True(t, strings.HasPrefix(string(space.Type), prefix), "%s: %s", id, space.Type)
		}
	}
}
