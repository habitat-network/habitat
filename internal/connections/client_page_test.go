package connections

import (
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.laravel.com/webtest"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/connections/testutil"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/slack"
	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/signin"
	telemetry_testutil "github.com/habitat-network/habitat/internal/telemetry/testutil"
)

const driveID = credentials.ProviderID("drive.google.com")

// googleProducts share one app, so one client serves them all.
var googleProducts = []credentials.ProviderID{
	driveID, "calendar.google.com", "gmail.google.com", "cloud.google.com",
}

const signingSecretField = "signing_secret"

// newClientFixture is a pageFixture whose Slack takes an org's own client,
// as do the four Google products, which share an app. openai.com takes none.
func newClientFixture(t *testing.T) *pageFixture {
	t.Helper()
	f := newPageFixture(t)
	f.store.ProviderInfo[slackID] = credentials.Provider{
		ID: slackID, Name: "Slack", App: "slack",
		ClientForm: helpers.OAuth2ClientForm{Extra: []credentials.Field{{
			Name: signingSecretField, Label: "Signing secret", Secret: true, Optional: true,
		}}},
	}
	for _, id := range googleProducts {
		f.store.ProviderInfo[id] = credentials.Provider{
			ID: id, App: "google", ClientForm: helpers.OAuth2ClientForm{},
		}
	}
	f.use()
	return f
}

// withClient gives testGroup its own Slack client, with a client secret.
func (f *pageFixture) withClient() {
	f.store.OrgClients = map[credentials.AppID]credentials.OrgClient{
		"slack": {ID: "row1", ClientID: "C123", HasSecret: true},
	}
	f.store.SecretNames = map[credentials.ClientID][]string{
		"row1": {helpers.ClientSecretKey},
	}
	f.use()
}

// clientLink is a client-page link for Slack, with overrides applied; an
// empty value removes a parameter.
func clientLink(overrides ...string) string {
	q := url.Values{"provider": {string(slackID)}, "org": {testGroup.String()}}
	for i := 0; i < len(overrides); i += 2 {
		if overrides[i+1] == "" {
			q.Del(overrides[i])
		} else {
			q.Set(overrides[i], overrides[i+1])
		}
	}
	return clientPagePath + "?" + q.Encode()
}

// returningClientLink is clientLink with a return_to that pear accepts.
func (f *pageFixture) returningClientLink() string {
	return clientLink("client_id", testApp, "return_to", appReturn)
}

func filledClient() clientPageForm {
	return clientPageForm{Values: map[string]string{
		"client_id": "C123", "client_secret": "cs-5ecret", signingSecretField: "sign-5ecret",
	}}
}

func TestClientPageProps(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)
	query := linkQuery(t, clientLink(), didA)
	self := signin.WithLoginHint(clientPagePath+"?"+query, "")

	b.visit(clientLink()).
		AssertInertia("connections/client").
		AssertProp("person", connectPerson{DID: didA, Handle: handleA.String()}).
		AssertProp("org", connectOrg{DID: testGroup, Name: "Gardeners"}).
		AssertProp("provider", connectProvider{ID: slackID, Name: "Slack"}).
		AssertProp("app", "slack").
		AssertProp("redirectUris", []string{
			testIssuer + "/oauth/credential-callback",
			testIssuer + "/mcp-oauth/callback",
		}).
		AssertProp("fields", []clientField{
			{EntryField: EntryField{Name: "client_id", Label: "Client ID"}},
			{EntryField: EntryField{
				Name: "client_secret", Label: "Client secret", Secret: true, Optional: true,
			}},
			{EntryField: EntryField{
				Name: signingSecretField, Label: "Signing secret", Secret: true, Optional: true,
			}},
		}).
		AssertProp("returnHost", "").
		AssertProp("query", query).
		AssertProp("self", self)
	require.NotContains(t, inertiaGet(b, clientLink()).Body, `"current"`)
}

func TestClientPageNeedsManageOnEveryProviderOfTheApp(t *testing.T) {
	f := newClientFixture(t)
	page := clientLink("provider", string(driveID))
	for _, id := range googleProducts[1:] {
		f.roles.unmanaged = map[string]bool{string(id): true}
		f.use()
		b := f.signedInAs(t, didA)

		requireError(b, page, http.StatusForbidden, msgAdminMustSetUp)
	}

	f.roles.unmanaged = nil
	f.use()
	f.signedInAs(t, didA).visit(page).AssertInertia("connections/client")
	requireError(f.signedInAs(t, didB), page, http.StatusForbidden, msgAdminMustSetUp)
}

func TestClientPageChecksTheLink(t *testing.T) {
	f := newClientFixture(t)
	anonymous := f.newBrowser(t)
	signIn := requireRedirect(t, anonymous.step(clientLink()))
	require.Equal(t, signin.PagePath, signIn.Path)
	require.Equal(t, clientLink(), signIn.Query().Get("return"))

	b := f.signedInAs(t, didA)
	for _, provider := range []string{"mcp", "nope", ""} {
		requireError(b, clientLink("provider", provider),
			http.StatusNotFound, msgConnectorUnavailable)
	}
	requireError(b, clientLink("org", "did:plc:nosuchorg"), http.StatusNotFound, msgNoSuchOrg)
}

func TestClientPageNoClientForm(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)

	requireError(b, clientLink("provider", string(openaiID)),
		http.StatusNotFound, msgNoClientForm)
	res := b.inertiaPostJSON(clientLink("provider", string(openaiID)), filledClient())
	res.AssertStatus(http.StatusNotFound)
	require.Empty(t, f.store.State.Puts)
}

func TestClientPageShowsClientIDNotSecret(t *testing.T) {
	f := newClientFixture(t)
	f.withClient()
	b := f.signedInAs(t, didA)

	shown := inertiaGet(b, clientLink())

	shown.AssertOK().
		AssertProp("current", currentClient{ClientID: "C123"}).
		// Which secrets are stored, never what they are.
		AssertProp("fields.1.set", true).
		AssertProp("fields.0.set", false).
		AssertProp("fields.2.set", false)
}

func TestClientPageSave(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)

	res := b.inertiaPostJSON(f.returningClientLink(), filledClient())

	require.Equal(t, http.StatusConflict, res.Status, res.Body)
	// The provider and no connection, so the app can tell a save from a visit.
	require.Equal(t, appReturn+"?provider=slack.com",
		res.Header.Get("X-Inertia-Location"))
	require.Equal(t, []testutil.PutCall{{Org: testGroup, In: credentials.NewClient{
		App: "slack", ClientID: "C123", Actor: didA,
		Secrets: map[string]string{
			"client_secret": "cs-5ecret", signingSecretField: "sign-5ecret",
		},
	}}}, f.store.State.Puts)
}

func TestClientPageSaveWithoutReturnShowsDone(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)

	b.inertiaPostJSON(clientLink(), filledClient()).AssertOK().
		AssertInertia("connections/done").
		AssertProp("message", msgConnected)
}

// The body names nothing but the client's own fields.
func TestClientPageIgnoresOtherBodyFields(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)

	b.inertiaPostJSON(clientLink(), map[string]any{
		"app": "google", "org": "did:plc:otherorg", "name": "mine",
		"values": map[string]string{
			"client_id": "C123", "client_secret": "cs", "app": "google", "other": "x",
		},
	}).AssertOK()

	require.Equal(t, []testutil.PutCall{{Org: testGroup, In: credentials.NewClient{
		App: "slack", ClientID: "C123", Actor: didA,
		Secrets: map[string]string{"client_secret": "cs"},
	}}}, f.store.State.Puts)
}

func TestClientPageEmptySecretKeepsStored(t *testing.T) {
	f := newClientFixture(t)
	f.withClient()
	b := f.signedInAs(t, didA)

	b.inertiaPostJSON(clientLink(), clientPageForm{Values: map[string]string{
		"client_id": "C123", "client_secret": "", signingSecretField: "  ",
	}}).AssertOK()

	require.Len(t, f.store.State.Puts, 1)
	require.Empty(t, f.store.State.Puts[0].In.Secrets)
}

func TestClientPageNewClientNeedsASecret(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)

	back := requireRedirect(t, b.inertiaPostJSON(clientLink(), clientPageForm{
		Values: map[string]string{"client_id": "C123"},
	}))

	b.visit(back.String()).
		AssertInertia("connections/client").
		AssertProp("error", msgClientSecretRequired).
		AssertProp("values", map[string]string{"client_id": "C123"})
	require.Empty(t, f.store.State.Puts)
}

// A new client needs its client secret: another secret will not do.
func TestClientPageNewClientNeedsItsClientSecret(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)

	back := requireRedirect(t, b.inertiaPostJSON(clientLink(), clientPageForm{
		Values: map[string]string{"client_id": "C123", signingSecretField: "sign-5ecret"},
	}))

	b.visit(back.String()).AssertProp("error", msgClientSecretRequired)
	require.Empty(t, f.store.State.Puts)
}

// realStore gives f a real credential store whose Slack client testGroup has
// entered, and returns its database.
func (f *pageFixture) realStore(t *testing.T) (*credentials.Store, *gorm.DB) {
	t.Helper()
	reg, err := credentials.NewRegistry(slack.New(slack.Config{}))
	require.NoError(t, err)
	db := dbtestutil.NewDB(t, credentials.Models())
	store, err := credentials.NewStore(
		db, encrypt.TestSealer(t), keyval_testutil.NewEncrypted(t), reg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	_, err = store.PutClient(t.Context(), testGroup, credentials.NewClient{
		App: slack.App, ClientID: "C123", Actor: didA,
		Secrets: map[string]string{"client_secret": "cs-5ecret", signingSecretField: "sign-5ecret"},
	})
	require.NoError(t, err)
	f.s.store = store
	return store, db
}

// storedClient is testGroup's client row as the database has it.
func storedClient(t *testing.T, db *gorm.DB) map[string]any {
	t.Helper()
	row := map[string]any{}
	require.NoError(t, db.Table("credential_clients").Take(&row).Error)
	return row
}

func TestClientPageNewIDNeedsClientSecret(t *testing.T) {
	f := newClientFixture(t)
	_, db := f.realStore(t)
	before := storedClient(t, db)
	b := f.signedInAs(t, didA)

	back := requireRedirect(t, b.inertiaPostJSON(clientLink(), clientPageForm{
		Values: map[string]string{"client_id": "C999", signingSecretField: "new-sign"},
	}))

	b.visit(back.String()).
		AssertProp("error", msgClientSecretRequired).
		AssertProp("current", currentClient{ClientID: "C123"})
	require.Equal(t, before, storedClient(t, db))
}

func TestClientPageUnreadableSecrets(t *testing.T) {
	f := newClientFixture(t)
	store, db := f.realStore(t)
	require.NoError(t, db.Exec("UPDATE credential_clients SET secret_enc = 'garbage'").Error)
	b := f.signedInAs(t, didA)
	logs := telemetry_testutil.CaptureLogs(t)

	b.visit(clientLink()).
		AssertInertia("connections/client").
		AssertProp("current", currentClient{ClientID: "C123"}).
		AssertProp("fields.1.set", false).
		AssertProp("fields.2.set", false)
	require.Contains(t, logs.String(), "level=ERROR")
	require.NotContains(t, logs.String(), "garbage")

	// There is nothing to keep, so the client secret must be entered.
	back := requireRedirect(t, b.inertiaPostJSON(clientLink(), clientPageForm{
		Values: map[string]string{"client_id": "C123", signingSecretField: "new-sign"},
	}))
	b.visit(back.String()).AssertProp("error", msgClientSecretRequired)
	require.Equal(t, "garbage", storedClient(t, db)["secret_enc"])

	b.inertiaPostJSON(clientLink(), clientPageForm{
		Values: map[string]string{"client_id": "C123", "client_secret": "repaired"},
	}).AssertOK().AssertInertia("connections/done")

	current, _, err := store.OrgClientFor(t.Context(), testGroup, slack.App)
	require.NoError(t, err)
	names, err := store.OrgClientSecretNames(t.Context(), testGroup, current.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"client_secret"}, names)
}

func TestClientPageSubmitRefusals(t *testing.T) {
	f := newClientFixture(t)
	f.withClient()

	// Signed out.
	signIn := requireRedirect(t,
		f.newBrowser(t).inertiaPostJSON(clientLink(), filledClient()))
	require.Equal(t, signin.PagePath, signIn.Path)

	// The person the page was shown to has since signed out, and another is in.
	b := f.signedInAs(t, didA, didB)
	page := clientLink("login_hint", didA.String())
	b.visit(page).AssertProp("person.did", didA.String())
	b.post(signin.SignOutPath, url.Values{"did": {didA.String()}, "return": {"/"}})
	signIn = requireRedirect(t, b.inertiaPostJSON(page, filledClient()))
	require.Equal(t, signin.PagePath, signIn.Path)
	require.Equal(t, didA.String(), signIn.Query().Get("login_hint"))

	// Not a member of the org.
	delete(f.roles.members, didB)
	f.use()
	b.inertiaPostJSON(clientLink(), filledClient()).
		AssertStatus(http.StatusNotFound).
		AssertProp("error.message", msgNoSuchOrg)

	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestClientPageInvalidForm(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)
	page := clientLink()

	posted := b.inertiaPostJSON(page, clientPageForm{
		Values: map[string]string{"client_secret": "cs-5ecret"},
	})

	back := requireRedirect(t, posted)
	require.Equal(t, clientPagePath+"?"+linkQuery(t, page, didA), back.RequestURI())
	shown := inertiaGet(b, back.RequestURI())
	shown.AssertOK().AssertProp("error", "client ID is required")
	require.NotContains(t, posted.Body+back.String()+shown.Body, "cs-5ecret")
	// The failure is shown once.
	require.NotContains(t, inertiaGet(b, back.RequestURI()).Body, "is required")
	require.Empty(t, f.store.State.Puts)
}

func TestClientPageSaveFails(t *testing.T) {
	f := newClientFixture(t)
	f.store.State.PutErr = errors.New("database is down: cs-5ecret")
	b := f.signedInAs(t, didA)
	logs := telemetry_testutil.CaptureLogs(t)

	back := requireRedirect(t, b.inertiaPostJSON(clientLink(), filledClient()))

	shown := inertiaGet(b, back.RequestURI())
	shown.AssertOK().
		AssertProp("error", msgClientSave).
		AssertProp("values", map[string]string{"client_id": "C123"})
	require.NotContains(t, shown.Body, "5ecret")
	require.Contains(t, logs.String(), "database is down")
	require.NotContains(t, logs.String(), "5ecret")
}

func TestClientPageFlashBelongsToItsLink(t *testing.T) {
	f := newClientFixture(t)
	f.store.State.PutErr = errors.New("database is down")
	b := f.signedInAs(t, didA, didB)
	f.roles.members[didB] = true
	f.use()
	page := clientLink("login_hint", didA.String())

	for name, other := range map[string]string{
		"provider": clientLink("provider", string(driveID), "login_hint", didA.String()),
		"person":   clientLink("login_hint", didB.String()),
	} {
		t.Run(name, func(t *testing.T) {
			b.t = t
			requireRedirect(t, b.inertiaPostJSON(page, filledClient()))

			shown := inertiaGet(b, other)

			shown.AssertOK().AssertInertia("connections/client")
			require.NotContains(t, shown.Body, "couldn't save")
			require.NotContains(t, shown.Body, "C123")
		})
	}
}

func TestClientPageChangeIDWhileInUse(t *testing.T) {
	f := newClientFixture(t)
	f.withClient()
	first := testutil.Conn(testGroup, "c1", string(slackID))
	second := testutil.Conn(testGroup, "c2", string(slackID))
	first.Name, second.Name = "work", "personal"
	f.store.ClientConns = map[credentials.ClientID][]credentials.Connection{
		"row1": {first, second},
	}
	f.store.State.PutErr = credentials.ErrClientInUse
	f.use()
	b := f.signedInAs(t, didA)

	back := requireRedirect(t, b.inertiaPostJSON(clientLink(), filledClient()))

	b.visit(back.String()).
		AssertInertia("connections/client").
		AssertProp("error", "Disconnect these connections before changing the client ID.").
		AssertProp("inUse", []string{"work", "personal"}).
		AssertProp("current", currentClient{ClientID: "C123"})
}

func TestClientPageCancel(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)

	f.requireReturned(t,
		b.inertiaPostJSON(f.returningClientLink(), clientPageForm{Cancel: true}),
		url.Values{"error": {"cancelled"}})
	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestClientPageSubmitRechecks(t *testing.T) {
	f := newClientFixture(t)
	f.withClient()

	res := f.signedInAs(t, didB).inertiaPostJSON(clientLink(), filledClient())
	res.AssertStatus(http.StatusForbidden).
		AssertProp("error.message", msgAdminMustSetUp)

	b := f.signedInAs(t, didA)
	req := b.newRequest(http.MethodPost, clientLink(), url.Values{"cancel": {"true"}})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res = b.client.Do(req)
	require.Equal(t, http.StatusForbidden, res.Status, res.Body)
	require.Equal(t, "token-mismatch", res.Header.Get("X-Csrf-Error"))

	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestClientPageSubmitUnreadableForm(t *testing.T) {
	f := newClientFixture(t)
	b := f.signedInAs(t, didA)

	res := b.inertiaPostJSON(clientLink(), map[string]any{
		"values": map[string]any{"client_secret": 123456},
	})

	res.AssertStatus(http.StatusBadRequest).AssertProp("error.message", msgBadForm)
	require.NotContains(t, res.Body, "123456")
	require.Equal(t, testutil.ConnectState{}, *f.store.State)
}

func TestConnectPageNotSetUpLinksToClientPage(t *testing.T) {
	f := newClientFixture(t)
	f.store.OptionErrs = map[credentials.ProviderID]error{
		slackID: credentials.ErrNoClient, openaiID: credentials.ErrNoClient,
	}
	f.use()
	b := f.signedInAs(t, didA)
	page := link("client_id", testApp, "return_to", appReturn)
	want := signin.WithLoginHint(f.returningClientLink(), didA)

	for _, res := range []*webtest.Response{
		inertiaGet(b, page), b.inertiaPostJSON(page, connectPageForm{Name: "work"}),
	} {
		res.AssertStatus(http.StatusConflict).
			AssertInertia("Error").
			AssertProp("error.message", msgNoClient).
			AssertProp("clientPage", want)
	}
	// The link leads to a page that opens.
	b.visit(want).AssertInertia("connections/client").AssertProp("person.did", didA.String())

	// Whoever may not use it sees only the message: a member who can't
	// manage, and anyone for a provider that takes no client.
	for who, tc := range map[syntax.DID]string{
		didB: link("owner", "member"),
		didA: link("provider", string(openaiID)),
	} {
		res := inertiaGet(f.signedInAs(t, who), tc)
		res.AssertStatus(http.StatusConflict).
			AssertProp("error.message", msgNoClient).
			AssertPropMissing("clientPage")
	}
}
