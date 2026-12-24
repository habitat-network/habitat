package access

import (
	"fmt"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	carol    = syntax.DID("did:plc:carol")
	stranger = syntax.DID("did:plc:stranger")
	docsType = syntax.NSID("com.example.docs")
)

func uri(authority syntax.DID, skey habitat_syntax.SpaceKey) habitat_syntax.SpaceURI {
	return habitat_syntax.ConstructSpaceURI(authority, docsType, skey)
}

func row(
	space habitat_syntax.SpaceURI,
	access string,
	kind SubjectKind,
	subject, typ, skey, detail string,
) spaceGrant {
	return spaceGrant{
		Space: habitat_syntax.ToModel(space), Access: access, SubjectKind: kind,
		Subject: subject, SubjectType: typ, SubjectSkey: skey, Detail: detail,
	}
}

func authorityOf(space habitat_syntax.SpaceURI) spaceGrant {
	return row(space, allAccess, SubjectUser, string(space.SpaceAuthority()), "", "", "")
}

func userGrant(space habitat_syntax.SpaceURI, a habitat_syntax.Access, did syntax.DID) spaceGrant {
	return row(space, string(a), SubjectUser, string(did), "", "", "")
}

func publicGrant(space habitat_syntax.SpaceURI, a habitat_syntax.Access) spaceGrant {
	return row(space, string(a), SubjectPublic, "", "", "", "")
}

func roleGrant(
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
	group syntax.DID,
	role string,
) spaceGrant {
	return row(space, string(a), SubjectRole, string(group), "", "", role)
}

// spaceGrantOf grants a on space to the holders of subjectAccess on subject.
func spaceGrantOf(
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
	subject habitat_syntax.SpaceURI,
	subjectAccess habitat_syntax.Access,
) spaceGrant {
	return row(space, string(a), SubjectSpace, string(subject.SpaceAuthority()),
		string(subject.SpaceType()), string(subject.SpaceKey()), string(subjectAccess))
}

func seed(t *testing.T, d *gorm.DB, rows ...any) {
	t.Helper()
	for _, r := range rows {
		require.NoError(t, d.Create(r).Error)
	}
}

const (
	read    = habitat_syntax.AccessRead
	create  = habitat_syntax.AccessCreate
	update  = habitat_syntax.AccessUpdate
	manageD = habitat_syntax.AccessManageDelete
)

func TestQueriesCheck(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		docs, team, org := uri(owner, "docs"), uri(owner, "team"), uri(owner, "org")
		open := uri(owner, "open")
		seed(t, d,
			authorityOf(docs),
			userGrant(docs, read, alice),
			roleGrant(docs, update, group, "editor"),
			&roleAssignee{GroupDid: group, Role: "editor", Member: bob},
			// docs#read ← team#read ← org#create ← carol
			spaceGrantOf(docs, read, team, read),
			spaceGrantOf(team, read, org, create),
			userGrant(org, create, carol),
			authorityOf(open),
			publicGrant(open, read),
			publicGrant(open, create),
			&spaceWriteBlock{Space: habitat_syntax.ToModel(open), Did: alice},
		)
		q := NewQueries(d)
		tests := []struct {
			name  string
			user  syntax.DID
			a     habitat_syntax.Access
			space habitat_syntax.SpaceURI
			want  bool
		}{
			{"authority holds every access", owner, manageD, docs, true},
			{"direct user row", alice, read, docs, true},
			{"direct row is for its access only", alice, create, docs, false},
			{"role assignee", bob, update, docs, true},
			{"role row is for its access only", bob, read, docs, false},
			{"two levels of space relations", carol, read, docs, true},
			{"space relation for another access", carol, create, docs, false},
			{"public read", stranger, read, open, true},
			{"public write", stranger, create, open, true},
			{"public write spares a blocked member", alice, create, open, false},
			{"public read still reaches a blocked member", alice, read, open, true},
			{"stranger", stranger, read, docs, false},
		}
		for _, tt := range tests {
			got, err := q.Check(t.Context(), tt.user, tt.a, tt.space)
			require.NoError(t, err, tt.name)
			require.Equal(t, tt.want, got, tt.name)
		}
	})
}

func TestQueriesCheckWrite(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		docs := uri(owner, "docs")
		seed(t, d, authorityOf(docs), userGrant(docs, create, alice), userGrant(docs, read, bob))
		q := NewQueries(d)
		for user, want := range map[syntax.DID]bool{owner: true, alice: true, bob: false} {
			got, err := q.CheckWrite(t.Context(), user, docs)
			require.NoError(t, err)
			require.Equal(t, want, got, user)
		}
	})
}

func TestQueriesCyclesTerminate(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		a, b := uri(owner, "a"), uri(owner, "b")
		seed(t, d,
			spaceGrantOf(a, read, b, read),
			spaceGrantOf(b, read, a, read),
			userGrant(b, read, alice),
		)
		q := NewQueries(d)
		got, err := q.Check(t.Context(), alice, read, a)
		require.NoError(t, err)
		require.True(t, got)
		got, err = q.Check(t.Context(), stranger, read, a)
		require.NoError(t, err)
		require.False(t, got)
		listed, err := q.ListSpaces(t.Context(), alice, read, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []habitat_syntax.SpaceURI{a, b}, listed)
		down, err := q.Downstream(t.Context(), a)
		require.NoError(t, err)
		require.Equal(t, []habitat_syntax.SpaceURI{b}, down)
	})
}

func TestQueriesDepthLimit(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		// chain[i] grants read to the readers of chain[i+1]; alice reads the last.
		chain := make([]habitat_syntax.SpaceURI, 30)
		for i := range chain {
			chain[i] = uri(owner, habitat_syntax.SpaceKey(fmt.Sprintf("s%02d", i)))
		}
		for i := range len(chain) - 1 {
			seed(t, d, spaceGrantOf(chain[i], read, chain[i+1], read))
		}
		seed(t, d, userGrant(chain[29], read, alice))
		q := NewQueries(d)
		for _, tt := range []struct {
			from int
			want bool
		}{{4, true}, {3, false}, {0, false}} {
			// From chain[from], alice's row is 29-from steps away.
			got, err := q.Check(t.Context(), alice, read, chain[tt.from])
			require.NoError(t, err)
			require.Equal(t, tt.want, got, "%d steps", 29-tt.from)
		}
		listed, err := q.ListSpaces(t.Context(), alice, read, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, chain[4:], listed)
	})
}

func TestQueriesListSpacesCoversEveryPolicy(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		own := uri(alice, "own")
		direct, viaRole, viaSpace, public := uri(owner, "direct"), uri(group, "role"),
			uri(owner, "via"), uri(owner, "public")
		other := habitat_syntax.ConstructSpaceURI(owner, "com.example.other", "x")
		unrelated := uri(owner, "unrelated")
		seed(t, d,
			authorityOf(own),
			authorityOf(direct), userGrant(direct, read, alice),
			authorityOf(viaRole), roleGrant(viaRole, read, group, "member"),
			&roleAssignee{GroupDid: group, Role: "member", Member: alice},
			authorityOf(viaSpace), spaceGrantOf(viaSpace, read, direct, read),
			authorityOf(public), publicGrant(public, read),
			authorityOf(other), userGrant(other, read, alice),
			authorityOf(unrelated), userGrant(unrelated, read, bob),
		)
		q := NewQueries(d)
		all, err := q.ListSpaces(t.Context(), alice, read, nil)
		require.NoError(t, err)
		require.ElementsMatch(t,
			[]habitat_syntax.SpaceURI{own, direct, viaRole, viaSpace, public, other}, all)
		typ := docsType
		docs, err := q.ListSpaces(t.Context(), alice, read, &typ)
		require.NoError(t, err)
		require.ElementsMatch(t,
			[]habitat_syntax.SpaceURI{own, direct, viaRole, viaSpace, public}, docs)
		writable, err := q.ListSpaces(t.Context(), alice, create, nil)
		require.NoError(t, err)
		require.Equal(t, []habitat_syntax.SpaceURI{own}, writable)
	})
}

func TestQueriesListSpacesThroughAuthority(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		team, s := uri(alice, "team"), uri(owner, "s")
		seed(t, d, authorityOf(team), authorityOf(s), spaceGrantOf(s, read, team, create))
		q := NewQueries(d)
		listed, err := q.ListSpaces(t.Context(), alice, read, nil)
		require.NoError(t, err)
		require.ElementsMatch(t, []habitat_syntax.SpaceURI{team, s}, listed)
	})
}

func TestQueriesDownstreamIsTransitive(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		a, b, c, x := uri(owner, "a"), uri(owner, "b"), uri(owner, "c"), uri(owner, "x")
		seed(t, d,
			spaceGrantOf(b, read, a, read),
			spaceGrantOf(c, create, b, update),
			spaceGrantOf(x, read, c, read),
			userGrant(a, read, alice),
		)
		down, err := NewQueries(d).Downstream(t.Context(), a)
		require.NoError(t, err)
		require.ElementsMatch(t, []habitat_syntax.SpaceURI{b, c, x}, down)
	})
}

func TestQueriesAudienceKeepsRolesUnexpanded(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		docs, members := uri(owner, "docs"), uri(group, "members")
		seed(t, d,
			authorityOf(docs), authorityOf(members),
			spaceGrantOf(docs, read, members, read),
			roleGrant(members, read, group, "member"),
			&roleAssignee{GroupDid: group, Role: "member", Member: bob},
			userGrant(docs, create, alice),
		)
		got, err := NewQueries(d).Audience(t.Context(), docs)
		require.NoError(t, err)
		require.False(t, got.Public)
		require.ElementsMatch(t, []syntax.DID{owner, group}, got.Users)
		require.Equal(t, []RoleRef{{Group: group, Role: "member"}}, got.Roles)
	})
}

func TestQueriesAudiencePublic(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		open, writeOnly := uri(owner, "open"), uri(owner, "write")
		seed(t, d, authorityOf(open), publicGrant(open, read),
			authorityOf(writeOnly), publicGrant(writeOnly, create))
		q := NewQueries(d)
		got, err := q.Audience(t.Context(), open)
		require.NoError(t, err)
		require.Equal(t, Audience{Public: true, Users: []syntax.DID{owner}}, got)
		got, err = q.Audience(t.Context(), writeOnly)
		require.NoError(t, err)
		require.False(t, got.Public, "public write is not public read")
	})
}

func TestQueriesCheckSpace(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		docs, team, org := uri(owner, "docs"), uri(owner, "team"), uri(owner, "org")
		seed(t, d, spaceGrantOf(docs, read, team, read), spaceGrantOf(team, read, org, create))
		q := NewQueries(d)
		for _, tt := range []struct {
			subject       habitat_syntax.SpaceURI
			subjectAccess habitat_syntax.Access
			a             habitat_syntax.Access
			want          bool
		}{
			{team, read, read, true},
			{org, create, read, true},
			{org, read, read, false},
			{team, read, create, false},
			{docs, read, read, true},
		} {
			got, err := q.CheckSpace(t.Context(), tt.subject, tt.subjectAccess, tt.a, docs)
			require.NoError(t, err)
			require.Equal(t, tt.want, got, "%s#%s", tt.subject, tt.subjectAccess)
		}
	})
}

func TestQueriesListSubjectsExpandsRoles(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		docs, team := uri(owner, "docs"), uri(owner, "team")
		seed(t, d,
			authorityOf(docs),
			userGrant(docs, read, alice),
			roleGrant(docs, read, group, "member"),
			&roleAssignee{GroupDid: group, Role: "member", Member: bob},
			&roleAssignee{GroupDid: group, Role: "admin", Member: stranger},
			spaceGrantOf(docs, read, team, read),
			userGrant(team, read, carol),
			publicGrant(docs, read),
			userGrant(docs, create, stranger),
		)
		got, err := NewQueries(d).ListSubjects(t.Context(), docs, read)
		require.NoError(t, err)
		require.Equal(t, []syntax.DID{alice, bob, carol, owner}, got.Users)
	})
}

func TestQueriesListSubjectsNamesItsSources(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		docs, team, wider := uri(owner, "docs"), uri(owner, "team"), uri(group, "wider")
		seed(t, d,
			authorityOf(docs),
			userGrant(docs, read, alice),
			roleGrant(docs, create, owner, "writer"),
			spaceGrantOf(docs, read, team, read),
			// Nothing is known of wider, as of a space that is gone.
			spaceGrantOf(team, read, wider, read),
			roleGrant(team, read, group, "member"),
			roleGrant(team, create, stranger, "admin"),
		)
		q := NewQueries(d)
		for access, want := range map[habitat_syntax.Access][]habitat_syntax.SpaceURI{
			read:                        {docs, team, wider, atgrp.MembersSpace(group)},
			create:                      {docs, atgrp.MembersSpace(owner)},
			habitat_syntax.AccessDelete: {docs},
		} {
			got, err := q.ListSubjects(t.Context(), docs, access)
			require.NoError(t, err)
			require.ElementsMatch(t, want, got.Sources, access)
		}
	})
}

func TestQueriesIsNamed(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		docs, team := uri(owner, "docs"), uri(owner, "team")
		seed(t, d,
			spaceGrantOf(docs, read, team, create),
			userGrant(docs, read, owner), roleGrant(docs, read, owner, "docs"),
		)
		for space, want := range map[habitat_syntax.SpaceURI]bool{
			team: true, docs: false, uri(group, "team"): false, uri(owner, "other"): false,
		} {
			got, err := NewQueries(d).IsNamed(t.Context(), space)
			require.NoError(t, err)
			require.Equal(t, want, got, space)
		}
	})
}

func TestQueriesInheriting(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		team, a, b, c := uri(owner, "team"), uri(owner, "a"), uri(owner, "b"), uri(owner, "c")
		seed(t, d,
			spaceGrantOf(a, read, team, read),
			spaceGrantOf(b, read, a, read),
			spaceGrantOf(c, create, team, read),
		)
		got, err := NewQueries(d).Inheriting(t.Context(), team, read)
		require.NoError(t, err)
		require.ElementsMatch(t, []habitat_syntax.SpaceURI{a, b}, got)
	})
}

func TestQueriesWithTxReadsUncommittedRows(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		docs := uri(owner, "docs")
		q := NewQueries(d)
		require.NoError(t, d.Transaction(func(tx *gorm.DB) error {
			seed(t, tx, userGrant(docs, read, alice))
			got, err := q.WithTx(tx).Check(t.Context(), alice, read, docs)
			require.NoError(t, err)
			require.True(t, got)
			return nil
		}))
		require.Same(t, q, q.WithTx(nil), "no transaction reads through q")
	})
}

// With the projector writing the rows, Queries agrees with the enforcer for
// every policy that states its grants.
func TestQueriesParity(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		ctx := t.Context()
		const reader, writer = syntax.DID("did:plc:reader"), syntax.DID("did:plc:writer")

		var cases []habitat_syntax.SpaceURI
		cases = append(cases, f.createSpace(t, owner, "personal",
			spaces.Policy{Type: spaces.PolicyPersonalSpace}))
		for _, policy := range []spaces.Policy{
			{Type: spaces.PolicyMemberSpace},
			{Type: spaces.PolicyMemberSpace, PublicRead: true},
			{Type: spaces.PolicyMemberSpace, PublicWrite: true},
		} {
			space := f.createSpace(t, owner,
				habitat_syntax.SpaceKey(fmt.Sprintf("m%d", len(cases))), policy)
			require.NoError(t, f.members.PutMember(ctx, space, reader,
				memberspace.Member{Read: true}))
			require.NoError(t, f.members.PutMember(ctx, space, writer,
				memberspace.Member{Read: true, Write: true}))
			cases = append(cases, space)
		}
		_, err := f.spaces.CreateSpace(ctx, group, habitat_syntax.AtgrpMembersSpaceType, "self",
			spaces.Policy{Type: spaces.PolicyPersonalSpace})
		require.NoError(t, err)
		f.putRole(t, "viewer")
		f.putRole(t, "editor")
		f.putMembership(t, reader, "viewer")
		f.putMembership(t, writer, "editor")
		for _, publicRead := range []bool{false, true} {
			space, err := f.groups.CreateSpace(ctx, group, docsType,
				habitat_syntax.SpaceKey(fmt.Sprintf("g%t", publicRead)), spaces.Policy{
					Type: spaces.PolicyAtgrp, PublicRead: publicRead,
					Grants: []spaces.AtgrpGrant{
						{Role: "viewer", Read: true},
						{Role: "editor", Read: true, Write: true},
					},
				})
			require.NoError(t, err)
			cases = append(cases, space)
		}

		enforcer := spacepolicy.NewEnforcer(f.spaces, f.registry,
			spacepolicy.SpaceOwnerAuthority{})
		q := NewQueries(d)
		for _, space := range cases {
			for _, user := range []syntax.DID{space.SpaceAuthority(), reader, writer, stranger} {
				for _, action := range []spacepolicy.Action{
					spacepolicy.ActionRead, spacepolicy.ActionWrite,
				} {
					decision, err := enforcer.Authorize(ctx, spacepolicy.Request{
						Space: space, Actor: spacepolicy.UserActor{DID: user}, Action: action,
					})
					require.NoError(t, err)
					var got bool
					if action == spacepolicy.ActionRead {
						got, err = q.Check(ctx, user, read, space)
					} else {
						got, err = q.CheckWrite(ctx, user, space)
					}
					require.NoError(t, err)
					require.Equal(t, decision.Allowed, got, "%s %s %s", space, user, action)
				}
			}
		}
	})
}
