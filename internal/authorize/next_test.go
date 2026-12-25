package authorize

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The first rows are the lines of the table in the design, in its order.
func TestNextStep(t *testing.T) {
	garden := &newGroup{Handle: "gardeners"}
	for name, tt := range map[string]struct {
		i                       interaction
		create, group, signedIn bool
		want                    step
	}{
		"a new group, not named yet": {create: true, want: askGroup},
		"no account":                 {want: askAccount},
		"a group, no member": {
			i: interaction{Account: testGroup}, group: true, want: askMember,
		},
		"a group's member hasn't signed in": {
			i: interaction{Account: testGroup, Actor: didA}, group: true, want: signInPerson,
		},
		"a group to create, its creator signed in": {
			i:      interaction{Actor: didA, NewGroup: garden, SignIn: "a"},
			create: true, signedIn: true, want: makeGroup,
		},
		"a person signed in": {
			i: interaction{Account: didA, SignIn: "a"}, signedIn: true, want: askConsent,
		},

		"a person hasn't signed in": {i: interaction{Account: didA}, want: signInPerson},
		"a new group, its creator hasn't signed in": {
			i: interaction{Actor: didA, NewGroup: garden}, create: true, want: signInPerson,
		},
		"a group's member signed in": {
			i:     interaction{Account: testGroup, Actor: didA, SignIn: "a"},
			group: true, signedIn: true, want: askConsent,
		},
		"a group, its member forgotten": {
			i: interaction{Account: testGroup}, group: true, signedIn: true, want: askMember,
		},
		"a group just created": {
			i:      interaction{Account: testGroup, Actor: didA, SignIn: "a"},
			create: true, group: true, signedIn: true, want: askConsent,
		},
		"a group just created, its creator signed out": {
			i:      interaction{Account: testGroup, Actor: didA, SignIn: "a"},
			create: true, group: true, want: signInPerson,
		},
		"a new group's handle was taken": {
			i: interaction{Actor: didA, SignIn: "a"}, create: true, signedIn: true, want: askGroup,
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tt.want, nextStep(tt.i, tt.create, tt.group, tt.signedIn))
		})
	}
}

func TestPoll(t *testing.T) {
	never := func() bool { return false }
	require.True(t, poll(t.Context(), time.Minute, func() bool { return true }))
	require.False(t, poll(t.Context(), time.Millisecond, never), "it gives up")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.False(t, poll(ctx, time.Hour, never), "it stops with its request")
}
