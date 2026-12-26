package authorize

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/oauthserver"
)

// fakeCredentialProviders accepts exactly the providers it lists.
type fakeCredentialProviders map[credentials.ProviderID]bool

func (f fakeCredentialProviders) Requestable(id credentials.ProviderID) bool { return f[id] }

func TestPARRejectsUnrequestableCredentialScope(t *testing.T) {
	// openai.com is requestable here, so only the scope itself is at fault.
	rejected := []string{
		"credential:*",
		"credential:openai.com?action=manage",
		"credential:openai.com?connection=c1",
		"credential:nosuch.example",
		"credential:mcp",
	}
	f := newBrowserFixtureWith(t, pearSetup{providers: fakeCredentialProviders{"openai.com": true}})
	// The client registers every scope it asks for, so fosite's own scope
	// check passes and the rejection comes from credential validation.
	f.app = newTestClientApp(t, "atproto "+strings.Join(rejected, " "))
	for _, scope := range rejected {
		t.Run(scope, func(t *testing.T) {
			flow := f.newFlow("state-0001")
			res, err := f.srv.Client().PostForm(f.srv.URL+"/oauth/par", url.Values{
				"client_id":             {f.app.clientID()},
				"redirect_uri":          {f.app.redirectURI()},
				"response_type":         {"code"},
				"scope":                 {"atproto " + scope},
				"state":                 {flow.state},
				"code_challenge":        {oauth2.S256ChallengeFromVerifier(flow.verifier)},
				"code_challenge_method": {"S256"},
			})
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			var out struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
			require.Equal(t, http.StatusBadRequest, res.StatusCode)
			require.Equal(t, "invalid_scope", out.Error)
		})
	}
}

func TestPARAcceptsRequestableCredentialScope(t *testing.T) {
	f := newBrowserFixtureWith(t, pearSetup{providers: fakeCredentialProviders{"openai.com": true}})
	f.app = newTestClientApp(t, "atproto credential:openai.com?action=proxy")
	flow := f.newFlow("state-0001")
	res, err := f.srv.Client().PostForm(f.srv.URL+"/oauth/par", url.Values{
		"client_id":             {f.app.clientID()},
		"redirect_uri":          {f.app.redirectURI()},
		"response_type":         {"code"},
		"scope":                 {"atproto credential:openai.com?action=proxy"},
		"state":                 {flow.state},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(flow.verifier)},
		"code_challenge_method": {"S256"},
	})
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	require.Equal(t, http.StatusCreated, res.StatusCode, string(body))
}

func TestAuthorizeRejectsUnrequestableCredentialScope(t *testing.T) {
	const scope = "credential:openai.com?action=manage"
	f := newBrowserFixtureWith(t, pearSetup{providers: fakeCredentialProviders{"openai.com": true}})
	f.app = newTestClientApp(t, "atproto "+scope)
	flow := f.newFlow("state-0001")
	b := newTestBrowser(t, f.srv)

	got := b.step("/oauth/authorize?" + url.Values{
		"client_id":             {f.app.clientID()},
		"redirect_uri":          {f.app.redirectURI()},
		"response_type":         {"code"},
		"scope":                 {"atproto " + scope},
		"state":                 {flow.state},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(flow.verifier)},
		"code_challenge_method": {"S256"},
		"login_hint":            {"did:web:example.did.com"},
	}.Encode())

	require.Equal(t, http.StatusSeeOther, got.status, got.body)
	loc, err := url.Parse(got.header.Get("Location"))
	require.NoError(t, err)
	require.Equal(t, f.app.redirectURI(), loc.Scheme+"://"+loc.Host+loc.Path)
	require.Equal(t, "invalid_scope", loc.Query().Get("error"))
}

func TestMCPAuthorizeRejectsUnrequestableCredentialScope(t *testing.T) {
	// The client's metadata registers the scope, so fosite's own scope check
	// passes and the refusal is mcpAuthorize's credential check.
	const scope = "credential:mcp"
	f := newBrowserFixtureWith(t, pearSetup{providers: fakeCredentialProviders{"openai.com": true}})
	f.app = newTestClientApp(t, "atproto "+scope)
	flow := f.newFlow("state-0001")
	b := newTestBrowser(t, f.srv)

	authorize := func(requested string) *url.URL {
		got := b.step(oauthserver.MCPAuthorizePath + "?" + url.Values{
			"client_id":             {f.app.clientID()},
			"redirect_uri":          {f.app.redirectURI()},
			"response_type":         {"code"},
			"scope":                 {requested},
			"state":                 {flow.state},
			"code_challenge":        {oauth2.S256ChallengeFromVerifier(flow.verifier)},
			"code_challenge_method": {"S256"},
			"resource":              {f.o.issuer + oauthserver.MCPResourcePath},
		}.Encode())
		require.Equal(t, http.StatusSeeOther, got.status, got.body)
		loc, err := url.Parse(got.header.Get("Location"))
		require.NoError(t, err)
		return loc
	}

	loc := authorize("atproto " + scope)
	require.Equal(t, f.app.redirectURI(), loc.Scheme+"://"+loc.Host+loc.Path)
	require.Equal(t, "invalid_scope", loc.Query().Get("error"))

	require.Equal(
		t,
		accountPath,
		authorize("atproto").Path,
		"the same client otherwise proceeds",
	)
}
