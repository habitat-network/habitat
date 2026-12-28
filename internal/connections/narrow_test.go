package connections

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNarrowCredentials(t *testing.T) {
	ready := func(provider string, actions []string, conns ...string) Entry {
		e := Entry{
			Provider: provider, Actions: actions, State: EntryReady,
			Connections: []EntryConnection{},
		}
		for _, id := range conns {
			e.Connections = append(e.Connections, EntryConnection{ID: id})
		}
		return e
	}
	x := ready("x.com", []string{"proxy"}, "c1", "c2")
	tests := []struct {
		name    string
		granted []string
		entries []Entry
		chosen  map[string][]string
		want    []string
		wantErr error
	}{
		{"all ticked is unchanged", []string{"atproto", "credential:x.com?action=proxy"},
			[]Entry{x}, map[string][]string{"x.com": {"c1", "c2"}},
			[]string{"atproto", "credential:x.com?action=proxy"}, nil},
		{"all ticked keeps a non-canonical request as written",
			[]string{"credential:x.com"}, []Entry{x},
			map[string][]string{"x.com": {"c1", "c2"}},
			[]string{"credential:x.com"}, nil},
		{"a subset names its connections", []string{"credential:x.com?action=proxy"},
			[]Entry{x}, map[string][]string{"x.com": {"c1"}},
			[]string{"credential:x.com?action=proxy&connection=c1"}, nil},
		{"none leaves the scope out", []string{"atproto", "credential:x.com?action=proxy"},
			[]Entry{x}, map[string][]string{"x.com": {}},
			[]string{"atproto"}, nil},
		{"an unoffered connection is refused", []string{"credential:x.com?action=proxy"},
			[]Entry{x}, map[string][]string{"x.com": {"c9"}},
			nil, ErrNotOffered},
		{"a provider not chosen for is untouched", []string{"credential:x.com?action=proxy"},
			[]Entry{x}, map[string][]string{"y.com": {"c1"}},
			[]string{"credential:x.com?action=proxy"}, nil},
		{"a role-narrowed scope is not widened",
			[]string{"credential:x.com?action=proxy&connection=c1&connection=c2"},
			[]Entry{x}, map[string][]string{"x.com": {"c1", "c2"}},
			[]string{"credential:x.com?action=proxy&connection=c1&connection=c2"}, nil},
		{"a role-narrowed scope is narrowed further",
			[]string{"credential:x.com?action=proxy&connection=c1&connection=c2"},
			[]Entry{x}, map[string][]string{"x.com": {"c2"}},
			[]string{"credential:x.com?action=proxy&connection=c2"}, nil},
		{"multiple actions keep each one", []string{"credential:x.com?action=proxy&action=token"},
			[]Entry{ready("x.com", []string{"proxy", "token"}, "c1", "c2")},
			map[string][]string{"x.com": {"c2"}},
			[]string{"credential:x.com?action=proxy&action=token&connection=c2"}, nil},
		{
			"an entry that is not ready is left out",
			[]string{"atproto", "credential:x.com?action=proxy"},
			[]Entry{{Provider: "x.com", State: EntryNeedsSetup}},
			nil,
			[]string{"atproto"},
			nil,
		},
		{"a connection of another provider is refused", []string{"credential:x.com?action=proxy"},
			[]Entry{x, ready("y.com", []string{"proxy"}, "c7")},
			map[string][]string{"x.com": {"c7"}}, nil, ErrNotOffered},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := narrowCredentials(tt.granted, tt.entries, tt.chosen)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestNarrowCredentialsKeepsMembersShareScope(t *testing.T) {
	entry := Entry{
		Provider: "share.com", Actions: []string{"proxy"}, State: EntryReady,
		MembersShare: true, Connections: []EntryConnection{{ID: "c1"}, {ID: "c2"}},
	}
	granted := []string{"atproto", "credential:share.com?action=proxy"}
	for name, chosen := range map[string]map[string][]string{
		"nothing chosen":     nil,
		"no org connection":  {"share.com": {}},
		"one org connection": {"share.com": {"c1"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := narrowCredentials(granted, []Entry{entry}, chosen)
			require.NoError(t, err)
			require.Equal(t, granted, got)
		})
	}
}

func TestNarrowCredentialsMembersShareDropsUnsupportedActions(t *testing.T) {
	entry := Entry{
		Provider: "share.com", Actions: []string{"proxy"}, State: EntryReady, MembersShare: true,
	}
	got, err := narrowCredentials(
		[]string{"credential:share.com?action=proxy&action=verify"}, []Entry{entry}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"credential:share.com?action=proxy"}, got)
}
