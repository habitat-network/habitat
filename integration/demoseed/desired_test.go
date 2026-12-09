package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	didAva   = "did:web:ava.test"
	didMaria = "did:web:maria.test"
	didNoah  = "did:web:noah.test"
	didSam   = "did:web:sam.test"
)

func buildTiny(t *testing.T) *Desired {
	t.Helper()
	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	d, err := Build(m, "testdata/sources")
	require.NoError(t, err)
	return d
}

func findSpace(t *testing.T, d *Desired, ref SpaceRef) Space {
	t.Helper()
	for _, s := range d.Spaces {
		if s.Ref == ref {
			return s
		}
	}
	require.Failf(t, "space not found", "%v", ref)
	return Space{}
}

func rkeys(s Space, collection string) []string {
	var out []string
	for _, r := range s.Records {
		if r.Collection == collection {
			out = append(out, r.RKey)
		}
	}
	return out
}

func TestBuildTeams(t *testing.T) {
	s := findSpace(t, buildTiny(t), SpaceRef{TypeTeam, "runtime"})
	require.False(t, s.MemberSpace)
	require.Equal(t, []UserRelation{{didAva, RoleManager}, {didMaria, RoleReader}}, s.UserRelations)
	require.Empty(t, s.SpaceRelations)
	require.Len(t, s.Records, 1)
	require.Equal(t, "network.habitat.demo.team.info", s.Records[0].Collection)
	require.Equal(t, "self", s.Records[0].RKey)
	require.Equal(t, map[string]any{
		"$type": "network.habitat.demo.team.info",
		"name":  "Serving Runtime",
	}, s.Records[0].Value)
}

func TestBuildLeadListedAsMemberIsManager(t *testing.T) {
	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	m.Teams[0].Members = append(m.Teams[0].Members, "ava@acme.com")
	d, err := Build(m, "testdata/sources")
	require.NoError(t, err)
	s := findSpace(t, d, SpaceRef{TypeTeam, "runtime"})
	require.Equal(t, []UserRelation{{didAva, RoleManager}, {didMaria, RoleReader}}, s.UserRelations)
}

func TestBuildPrivateChannel(t *testing.T) {
	s := findSpace(t, buildTiny(t), SpaceRef{TypeChannel, "C01PRIV"})
	require.True(t, s.MemberSpace)
	require.Equal(t, []string{didAva, didMaria}, s.Members)
	require.Empty(t, s.UserRelations)
	require.Empty(t, s.SpaceRelations)
	require.Len(t, s.Records, 2)
	require.Equal(t, "network.habitat.demo.slack.channel.info", s.Records[0].Collection)
	require.Equal(t, "self", s.Records[0].RKey)
	require.Equal(t, true, s.Records[0].Value["isPrivate"])
	require.Equal(t, "eng-private", s.Records[0].Value["name"])
	require.Equal(t, []string{"1700000001"}, rkeys(s, CollectionThread))
}

func TestBuildPublicChannelListsEveryone(t *testing.T) {
	s := findSpace(t, buildTiny(t), SpaceRef{TypeChannel, "C02PUB"})
	require.Equal(t, []string{didAva, didMaria, didNoah, didSam}, s.Members)
	require.Equal(t, false, s.Records[0].Value["isPrivate"])
}

func TestBuildDriveInheritsFromTeams(t *testing.T) {
	s := findSpace(t, buildTiny(t), SpaceRef{TypeDrive, "0ADRIVE1"})
	require.False(t, s.MemberSpace)
	require.Equal(t, []SpaceRelation{
		{SpaceRef{TypeTeam, "runtime"}, RoleReader, RoleWriter},
		{SpaceRef{TypeTeam, "sales"}, RoleReader, RoleReader},
	}, s.SpaceRelations)
	require.Empty(t, s.UserRelations)
	require.Equal(t, []string{"self"}, rkeys(s, "network.habitat.demo.gdrive.drive.info"))
	require.Equal(t, []string{"F1"}, rkeys(s, CollectionFile))
}

func TestBuildSharedFile(t *testing.T) {
	s := findSpace(t, buildTiny(t), SpaceRef{TypeSharedFile, "F2"})
	drive := SpaceRef{TypeDrive, "0ADRIVE1"}
	require.Equal(t, []SpaceRelation{
		{drive, RoleReader, RoleReader},
		{drive, RoleWriter, RoleWriter},
		{drive, RoleManager, RoleManager},
	}, s.SpaceRelations)
	require.Equal(t, []UserRelation{{didSam, RoleReader}}, s.UserRelations)
	require.Len(t, s.Records, 1)
	require.Equal(t, CollectionFile, s.Records[0].Collection)
	require.Equal(t, "F2", s.Records[0].RKey)
}

func TestBuildSharedFileTeamShare(t *testing.T) {
	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	m.GDrive[0].Files[1].Shares = append(m.GDrive[0].Files[1].Shares,
		Share{Team: "sales", Role: RoleWriter})
	d, err := Build(m, "testdata/sources")
	require.NoError(t, err)
	s := findSpace(t, d, SpaceRef{TypeSharedFile, "F2"})
	require.Len(t, s.SpaceRelations, 4)
	require.Contains(t, s.SpaceRelations,
		SpaceRelation{SpaceRef{TypeTeam, "sales"}, RoleReader, RoleWriter})
}

func TestBuildProject(t *testing.T) {
	s := findSpace(t, buildTiny(t), SpaceRef{TypeProject, "INT"})
	require.Equal(t, []SpaceRelation{
		{SpaceRef{TypeTeam, "runtime"}, RoleReader, RoleWriter},
	}, s.SpaceRelations)
	require.Equal(t, []string{"INT-1"}, rkeys(s, CollectionIssue))
	require.Equal(t, "INT", s.Records[0].Value["projectKey"])
	require.Equal(t, "Internal Support", s.Records[0].Value["name"])
}

func TestBuildIsDeterministic(t *testing.T) {
	a, b := buildTiny(t), buildTiny(t)
	require.Equal(t, a, b)
	var refs []SpaceRef
	for _, s := range a.Spaces {
		refs = append(refs, s.Ref)
	}
	require.Equal(t, []SpaceRef{
		{TypeTeam, "runtime"},
		{TypeTeam, "sales"},
		{TypeChannel, "C01PRIV"},
		{TypeChannel, "C02PUB"},
		{TypeDrive, "0ADRIVE1"},
		{TypeSharedFile, "F2"},
		{TypeProject, "INT"},
	}, refs)
}

func TestSpaceRefURI(t *testing.T) {
	require.Equal(t, "at://did:web:acme.test/space/network.habitat.demo.team/runtime",
		SpaceRef{TypeTeam, "runtime"}.URI("did:web:acme.test"))
}

func TestBuildRejectsDuplicateRKey(t *testing.T) {
	// Two different files carrying the same thread_ts, listed in one channel.
	src := t.TempDir()
	original, err := os.ReadFile("testdata/sources/slack/priv/1700000001-a.json")
	require.NoError(t, err)
	for _, name := range []string{"first.json", "second.json"} {
		require.NoError(t, os.WriteFile(filepath.Join(src, name), original, 0o600))
	}
	m := &Manifest{Slack: []Channel{{
		ID: "C01", Name: "c", Threads: []string{"first.json", "second.json"},
	}}}
	_, err = Build(m, src)
	require.ErrorContains(t, err, "duplicate")
	require.ErrorContains(t, err, "first.json")
	require.ErrorContains(t, err, "second.json")
}

func TestBuildRejectsProjectKeyMismatch(t *testing.T) {
	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	m.Jira[0].Key = "CS"
	_, err = Build(m, "testdata/sources")
	require.ErrorContains(t, err, `"INT-1"`)
	require.ErrorContains(t, err, `"CS"`)
}

func TestBuildRejectsMissingDocument(t *testing.T) {
	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	m.Slack[0].Threads = []string{"slack/priv/not-there.json"}
	_, err = Build(m, "testdata/sources")
	require.ErrorContains(t, err, "not-there.json")
}

func TestBuildRejectsConflictingGrants(t *testing.T) {
	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	m.GDrive[0].Grants = append(m.GDrive[0].Grants, Grant{Team: "runtime", Role: RoleReader})
	_, err = Build(m, "testdata/sources")
	require.ErrorContains(t, err, "0ADRIVE1")
	require.ErrorContains(t, err, `team "runtime" more than once`)
}
