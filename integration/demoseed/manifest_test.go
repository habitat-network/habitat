package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDIDForEmail(t *testing.T) {
	did, err := DIDForEmail("ava@acme.com")
	require.NoError(t, err)
	require.Equal(t, "did:web:ava.test", did)
	_, err = DIDForEmail("ava@example.com")
	require.ErrorContains(t, err, "acme.com")
	_, err = DIDForEmail("not-an-email")
	require.Error(t, err)
}

func TestLoadTiny(t *testing.T) {
	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	require.Equal(
		t,
		[]string{"ava@acme.com", "maria@acme.com", "noah@acme.com", "sam@acme.com"},
		m.AllUsers(),
	)
	require.Len(t, m.Teams, 2)
	require.True(t, m.Slack[0].Private)
	require.Equal(t, Role("reader"), m.GDrive[0].Files[1].Shares[0].Role)
	require.Equal(t, "INT", m.Jira[0].Key)
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load("testdata/does-not-exist.yaml")
	require.Error(t, err)
}

func TestValidateRejects(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(m *Manifest)
		want   string
	}{
		{
			"unknown team in grant",
			func(m *Manifest) { m.GDrive[0].Grants[0].Team = "nope" },
			`unknown team "nope"`,
		},
		{
			"unknown role",
			func(m *Manifest) { m.Jira[0].Grants[0].Role = "admin" },
			`unknown role "admin"`,
		},
		{
			"duplicate channel id",
			func(m *Manifest) { m.Slack[1].ID = "C01PRIV" },
			`duplicate channel id "C01PRIV"`,
		},
		{
			"duplicate file id across drives",
			func(m *Manifest) {
				m.GDrive = append(m.GDrive, Drive{
					ID:    "0ADRIVE2",
					Name:  "other",
					Files: []File{{ID: "F1", Path: "google_drive/shared_drives/eng/f1.json"}},
				})
			},
			`duplicate file id "F1"`,
		},
		{
			"private channel without members",
			func(m *Manifest) { m.Slack[0].Members = nil },
			`private channel "C01PRIV" has no members`,
		},
		{
			"share with user and team",
			func(m *Manifest) { m.GDrive[0].Files[1].Shares[0].Team = "sales" },
			"exactly one of user or team",
		},
		{
			"share with neither user nor team",
			func(m *Manifest) { m.GDrive[0].Files[1].Shares[0].User = "" },
			"exactly one of user or team",
		},
		{
			"channel id is not a record key",
			func(m *Manifest) { m.Slack[0].ID = "C 01" },
			"not a valid record key",
		},
		{
			"member outside acme.com",
			func(m *Manifest) { m.Slack[0].Members[0] = "x@other.com" },
			"acme.com",
		},
		{
			"duplicate team id",
			func(m *Manifest) { m.Teams[1].ID = "runtime" },
			`duplicate team id "runtime"`,
		},
		{
			"share names unknown team",
			func(m *Manifest) {
				m.GDrive[0].Files[1].Shares[0] = Share{Team: "ghost", Role: "reader"}
			},
			`unknown team "ghost"`,
		},
		{
			"file without a path",
			func(m *Manifest) { m.GDrive[0].Files[0].Path = "" },
			`file "F1" has no path`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := Load("testdata/tiny.yaml")
			require.NoError(t, err)
			tt.mutate(m)
			require.ErrorContains(t, m.Validate(), tt.want)
		})
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	m.GDrive[0].Grants[0].Team = "nope"
	m.Jira[0].Grants[0].Role = "admin"
	err = m.Validate()
	require.ErrorContains(t, err, `unknown team "nope"`)
	require.ErrorContains(t, err, `unknown role "admin"`)
}
