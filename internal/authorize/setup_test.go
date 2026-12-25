package authorize

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/connections"
	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/signin"
)

// pearSetup is what a test chooses about the pear it runs. Every field but
// logins has a default, given beside it.
type pearSetup struct {
	logins    *login.Router      // required
	directory identity.Directory // one that resolves everyone to testPerson
	db        *gorm.DB           // a new one
	kv        keyval.Store       // a new one
	groups    Groups             // fakeGroups{}
	creator   GroupCreator       // nil: no prompt=create
	// credentials and providers are nil by default, for no credentials.
	credentials connections.Store
	providers   connections.Providers
}

// testPear is the OAuth part of pear, for tests to serve.
type testPear struct {
	*oauthserver.OAuthServer
	issuer    string
	signin    *signin.Service
	authorize *Service
	// now is the clock sign-ins are recorded and expire by. A test may move it.
	now func() time.Time
}

// newPear puts the packages together as services.New does.
func newPear(t *testing.T, s pearSetup) *testPear {
	t.Helper()
	if s.directory == nil {
		s.directory = pdsoauth.NewDummyDirectory("http://pds.url")
	}
	if s.db == nil {
		s.db = dbtestutil.NewDB(t, oauthserver.Models())
	}
	if s.kv == nil {
		s.kv = keyval_testutil.New(t)
	}
	if s.groups == nil {
		s.groups = fakeGroups{}
	}
	p := &testPear{issuer: mcpTestOrigin, now: time.Now}
	var err error
	p.signin, err = signin.New(
		s.logins, s.directory, nil, s.groups.IsGroup, s.kv, noop.Meter{},
		func() time.Time { return p.now() },
	)
	require.NoError(t, err)
	conns := connections.New(s.credentials, s.providers, s.groups, p.signin, s.kv, p.issuer)
	p.OAuthServer, err = oauthserver.NewOAuthServer(
		encrypt.TestKey, s.directory, s.db, s.kv, noop.Meter{}, p.issuer,
		oauthserver.NewJWTBearerStore(),
		oauthserver.Hooks{
			CheckScopes:   conns.CheckRequested,
			ResolveHint:   p.signin.Resolve,
			CodeExchanged: RecordAppAccess(s.groups),
		},
	)
	require.NoError(t, err)
	p.authorize, err = New(
		p.OAuthServer, p.signin, conns, s.groups, s.creator, s.directory, s.kv, noop.Meter{},
	)
	require.NoError(t, err)
	return p
}
