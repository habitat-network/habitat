package connections

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

const (
	notesID = credentials.ProviderID("notes.example")
	crmID   = credentials.ProviderID("crm.example")
	sandbox = "test.crm.example"
)

// newMemberFixture is newPageFixture with a provider whose member connections
// can be shared, and one with a choice of hosts to sign in at.
func newMemberFixture(t *testing.T) *pageFixture {
	t.Helper()
	f := newPageFixture(t)
	f.store.ProviderInfo[notesID] = credentials.Provider{ID: notesID, Shareable: true}
	f.store.ProviderInfo[crmID] = credentials.Provider{
		ID: crmID,
		CheckLoginHost: func(host string) error {
			if host != sandbox {
				return errors.New("not a host of ours")
			}
			return nil
		},
	}
	for _, id := range []credentials.ProviderID{notesID, crmID} {
		f.store.Options[id] = credentials.ConnectOption{Kind: credentials.ConnectRedirect}
	}
	f.store.State.StartURL = slackAuthURL
	return f
}

func memberLink(provider credentials.ProviderID, overrides ...string) string {
	return link(append(
		[]string{"provider", string(provider), "owner", "member"}, overrides...)...)
}

func TestConnectPageOffersSharing(t *testing.T) {
	f := newMemberFixture(t)
	f.store.Conns = []credentials.Connection{{
		ID: "bobs", Org: testGroup, Member: didA, Provider: notesID,
	}}
	f.use()
	b := f.signedInAs(t, didA)
	for name, tc := range map[string]struct {
		link             string
		shareable, share bool
	}{
		"by default":        {memberLink(notesID), true, false},
		"ticked":            {memberLink(notesID, "share", "1"), true, true},
		"for the org":       {memberLink(notesID, "owner", "org", "share", "1"), false, false},
		"not shareable":     {memberLink(slackID, "share", "1"), false, false},
		"on reconnecting":   {memberLink(notesID, "reconnect", "bobs", "share", "1"), false, false},
		"some other choice": {memberLink(notesID, "share", "yes"), true, false},
	} {
		t.Run(name, func(t *testing.T) {
			b.visit(tc.link).
				AssertProp("shareable", tc.shareable).
				AssertProp("share", tc.share)
			b.inertiaPostJSON(tc.link, connectPageForm{Name: "work", Shared: true})
			starts := f.store.State.Starts
			require.Equal(t, tc.shareable, starts[len(starts)-1].Shared)
		})
	}

	// How the member left the box counts, not the link.
	b.inertiaPostJSON(memberLink(notesID, "share", "1"), connectPageForm{Name: "work"})
	starts := f.store.State.Starts
	require.False(t, starts[len(starts)-1].Shared)
}

func TestConnectPageFailureKeepsTheShareBox(t *testing.T) {
	f := newMemberFixture(t)
	b := f.signedInAs(t, didB)
	page := memberLink(notesID, "share", "1")

	unnamed := b.inertiaPostJSON(page, connectPageForm{})

	b.visit(requireRedirect(t, unnamed).RequestURI()).AssertProp("share", false)
}

func TestConnectPageLoginHost(t *testing.T) {
	f := newMemberFixture(t)
	b := f.signedInAs(t, didB)
	page := memberLink(crmID, "login_host", "Test.CRM.example")

	b.visit(page).AssertProp("loginHost", sandbox)
	b.visit(memberLink(crmID)).AssertProp("loginHost", "")

	b.inertiaPostJSON(page, connectPageForm{Name: "work"})
	b.inertiaPostJSON(memberLink(crmID), connectPageForm{Name: "work"})
	require.Len(t, f.store.State.Starts, 2)
	require.Equal(t, credentials.Params{credentials.LoginHostParam: sandbox},
		f.store.State.Starts[0].Params)
	require.Empty(t, f.store.State.Starts[1].Params)
}

func TestConnectPageRefusesLoginHost(t *testing.T) {
	f := newMemberFixture(t)
	b := f.signedInAs(t, didB)
	for name, page := range map[string]string{
		"not one of the provider's": memberLink(crmID, "login_host", "evil.example"),
		"no choice of host":         memberLink(slackID, "login_host", sandbox),
	} {
		t.Run(name, func(t *testing.T) {
			requireError(b, page, http.StatusBadRequest, msgBadLoginHost)
			b.inertiaPostJSON(page, connectPageForm{Name: "work"}).
				AssertStatus(http.StatusBadRequest)
			require.Empty(t, f.store.State.Starts)
		})
	}
}

func TestConnectPageReconnectKeepsTheLoginHost(t *testing.T) {
	f := newMemberFixture(t)
	f.store.Conns = []credentials.Connection{{
		ID: "bobs", Org: testGroup, Member: didB, Provider: crmID,
		Params: credentials.Params{credentials.LoginHostParam: sandbox},
	}}
	f.use()
	b := f.signedInAs(t, didB)
	page := memberLink(crmID, "reconnect", "bobs")

	b.visit(page).AssertProp("loginHost", sandbox)
	b.inertiaPostJSON(page, connectPageForm{})
	require.Len(t, f.store.State.Starts, 1)
	require.Equal(t, credentials.Params{credentials.LoginHostParam: sandbox},
		f.store.State.Starts[0].Params)
}

// GitHub installs an app for an org, but takes a member's token in a form.
func TestConnectPageMemberConnectsTheirOwnWay(t *testing.T) {
	f := newPageFixture(t)
	f.store.MemberOptions = map[credentials.ProviderID]credentials.ConnectOption{
		slackID: f.store.Options[openaiID],
	}
	f.use()
	b := f.signedInAs(t, didA)

	b.visit(link()).AssertProp("kind", "redirect")
	b.visit(memberLink(slackID)).AssertProp("kind", "form")
	res := b.inertiaPostJSON(memberLink(slackID), keyForm())

	res.AssertOK().AssertInertia("connections/done")
	require.Equal(t, []credentials.ConnectInput{
		{Org: testGroup, Member: didA, Provider: slackID, Name: "work", Actor: didA},
	}, f.store.State.Forms)
}

func TestConnectPageFormConnectIsShared(t *testing.T) {
	f := newMemberFixture(t)
	f.store.Options[notesID] = f.store.Options[openaiID]
	f.use()
	b := f.signedInAs(t, didB)
	form := keyForm()
	form.Shared = true

	b.inertiaPostJSON(memberLink(notesID), form).AssertOK()

	require.Len(t, f.store.State.Forms, 1)
	require.True(t, f.store.State.Forms[0].Shared)
}

func TestConnectPageReconnectSaysItIsShared(t *testing.T) {
	f := newMemberFixture(t)
	f.store.Conns = []credentials.Connection{
		{ID: "shared", Org: testGroup, Member: didB, Provider: notesID, Shared: true},
		{ID: "kept", Org: testGroup, Member: didB, Provider: notesID},
	}
	f.use()
	b := f.signedInAs(t, didB)

	b.visit(memberLink(notesID, "reconnect", "shared")).AssertProp("alreadyShared", true)
	b.visit(memberLink(notesID, "reconnect", "kept")).AssertProp("alreadyShared", false)
	b.visit(memberLink(notesID)).AssertProp("alreadyShared", false)
}
