package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	tc "github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/urfave/cli/v3"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/gong"
	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	"github.com/habitat-network/habitat/internal/credentials/providers/notion"
	"github.com/habitat-network/habitat/internal/credentials/providers/salesforce"
	"github.com/habitat-network/habitat/internal/credentials/providers/slack"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/pear/services"
)

func TestStartup_Sqlite(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	requireStartupHealthy(t, "sqlite://"+dbPath)
}

func TestStartup_Postgres(t *testing.T) {
	ctx := context.Background()

	container, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("pear"),
		postgres.WithUsername("pear"),
		postgres.WithPassword("pear"),
		tc.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
		),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = container.Terminate(ctx) })

	connStr, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	requireStartupHealthy(t, connStr)
}

// A database created with a non-UTF8 encoding reports that encoding as the
// connection's client_encoding unless the client asks otherwise, and pgx refuses
// parameterized simple-protocol queries in that case. Simple protocol is what
// connection poolers like PgBouncer require. Startup must still succeed.
func TestStartup_PostgresNonUTF8Database(t *testing.T) {
	ctx := context.Background()

	container, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("pear"),
		postgres.WithUsername("pear"),
		postgres.WithPassword("pear"),
		tc.WithEnv(map[string]string{
			"POSTGRES_INITDB_ARGS": "--encoding=SQL_ASCII --locale=C",
		}),
		tc.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
		),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = container.Terminate(ctx) })

	connStr, err := container.ConnectionString(
		ctx,
		"sslmode=disable",
		"default_query_exec_mode=simple_protocol",
	)
	require.NoError(t, err)

	requireStartupHealthy(t, connStr)
}

// requireStartupHealthy boots the pear server against the given database DSN and
// asserts it comes up and serves /health, failing if it exits early. It drives
// the shared startup path so both the SQLite and Postgres tests exercise the
// same boot sequence, differing only in the backing store.
func requireStartupHealthy(t *testing.T, dbDSN string) {
	t.Helper()
	port := freePort(t)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	flags := append(testFlags(t, dbDSN), "--port="+port)

	// Deploys run pear migrate before pear serve, which doesn't migrate.
	// Migrate gets no UI build: only serve builds the UI.
	migrate := &cli.Command{Flags: getFlags(), Commands: commands()}
	require.NoError(t, migrate.Run(ctx, append([]string{"pear", "migrate"}, flags...)))

	cmd := &cli.Command{Flags: getFlags(), Commands: commands()}
	args := append([]string{"pear", "serve", "--ui_public_dir=" + uiPublicDir(t)}, flags...)

	// serve() blocks until ctx is cancelled; drive it on a goroutine and surface
	// any startup error via the channel so a failed boot fails the test.
	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Run(ctx, args) }()

	require.Eventually(t, func() bool {
		select {
		case err := <-errCh:
			require.NoError(t, err, "server exited before becoming healthy")
		default:
		}
		resp, err := http.Get(fmt.Sprintf("http://localhost:%s/health", port))
		if err != nil {
			return false
		}
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode == http.StatusOK
	}, 30*time.Second, 100*time.Millisecond, "server never became healthy")

	requireUIMounted(t, port)

	cancel()
	<-errCh
}

// testFlags returns the flags pear needs to start on dbDSN, with throwaway
// secrets.
func testFlags(t *testing.T, dbDSN string) []string {
	t.Helper()
	// The secret flags are base64-decoded by encrypt.ParseKey, so pass the
	// encoded form of the 32-byte test key rather than the raw bytes.
	key := base64.StdEncoding.EncodeToString(encrypt.TestKey)
	keyset, err := encrypt.GenerateKeyset()
	require.NoError(t, err)
	signingKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	return []string{
		"--domain=localhost",
		"--db=" + dbDSN,
		"--pds_cred_encrypt_key=" + key,
		"--credential_keyset=" + base64.StdEncoding.EncodeToString(keyset),
		"--oauth_server_secret=" + key,
		"--oauth_client_secret=" + key,
		"--space_signing_key=" + signingKey.Multibase(),
	}
}

// buildServices builds pear's services from flags and passes them to use.
func buildServices(t *testing.T, flags []string, use func(*services.Services)) error {
	t.Helper()
	cmd := &cli.Command{
		Flags: getFlags(),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			cfg, err := configFromFlags(cmd)
			if err != nil {
				return err
			}
			s, err := services.New(ctx, cfg)
			if err != nil {
				return err
			}
			defer func() { require.NoError(t, s.Close()) }()
			use(s)
			return nil
		},
	}
	return cmd.Run(t.Context(), append([]string{"pear"}, flags...))
}

func TestServicesBuildCredentialStore(t *testing.T) {
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "test.db")
	flags := testFlags(t, dsn)
	// services.New needs the schema pear migrate creates.
	migrate := &cli.Command{Flags: getFlags(), Commands: commands()}
	require.NoError(t, migrate.Run(t.Context(), append([]string{"pear", "migrate"}, flags...)))
	require.NoError(t, buildServices(t, flags, func(s *services.Services) {
		require.NotNil(t, s.Credentials)
	}))
}

func TestServicesHabitatCredentialClients(t *testing.T) {
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "test.db")
	flags := testFlags(t, dsn)
	migrate := &cli.Command{Flags: getFlags(), Commands: commands()}
	require.NoError(t, migrate.Run(t.Context(), append([]string{"pear", "migrate"}, flags...)))
	org := syntax.DID("did:plc:org")

	t.Run("set", func(t *testing.T) {
		set := append(slices.Clone(flags),
			"--credential_google_client_id=google-id",
			"--credential_google_client_secret=google-secret",
		)
		require.NoError(t, buildServices(t, set, func(s *services.Services) {
			opt, err := s.Credentials.ConnectOptionFor(t.Context(), org, google.Drive)
			require.NoError(t, err)
			require.Equal(t, credentials.ConnectRedirect, opt.Kind)
			// Slack's client is not set.
			_, err = s.Credentials.ConnectOptionFor(t.Context(), org, slack.ID)
			require.ErrorIs(t, err, credentials.ErrNoClient)
		}))
	})

	t.Run("slack", func(t *testing.T) {
		set := append(slices.Clone(flags),
			"--credential_slack_client_id=slack-id",
			"--credential_slack_client_secret=slack-secret",
			"--credential_slack_signing_secret=signing",
		)
		require.NoError(t, buildServices(t, set, func(s *services.Services) {
			opt, err := s.Credentials.ConnectOptionFor(t.Context(), org, slack.ID)
			require.NoError(t, err)
			require.Equal(t, credentials.ConnectRedirect, opt.Kind)
		}))
	})

	t.Run("notion", func(t *testing.T) {
		set := append(slices.Clone(flags),
			"--credential_notion_client_id=notion-id",
			"--credential_notion_client_secret=notion-secret",
		)
		require.NoError(t, buildServices(t, set, func(s *services.Services) {
			opt, err := s.Credentials.ConnectOptionFor(t.Context(), org, notion.ID)
			require.NoError(t, err)
			require.Equal(t, credentials.ConnectRedirect, opt.Kind)
		}))
	})

	t.Run("salesforce", func(t *testing.T) {
		set := append(slices.Clone(flags),
			"--credential_salesforce_client_id=salesforce-id",
			"--credential_salesforce_client_secret=salesforce-secret",
		)
		require.NoError(t, buildServices(t, set, func(s *services.Services) {
			opt, err := s.Credentials.ConnectOptionFor(t.Context(), org, salesforce.ID)
			require.NoError(t, err)
			require.Equal(t, credentials.ConnectRedirect, opt.Kind)
		}))
	})

	t.Run("gong", func(t *testing.T) {
		set := append(slices.Clone(flags),
			"--credential_gong_client_id=gong-id",
			"--credential_gong_client_secret=gong-secret",
		)
		require.NoError(t, buildServices(t, set, func(s *services.Services) {
			opt, err := s.Credentials.ConnectOptionFor(t.Context(), org, gong.ID)
			require.NoError(t, err)
			require.Equal(t, credentials.ConnectRedirect, opt.Kind)
		}))
	})

	t.Run("unset", func(t *testing.T) {
		require.NoError(t, buildServices(t, flags, func(s *services.Services) {
			_, err := s.Credentials.ConnectOptionFor(t.Context(), org, google.Drive)
			require.ErrorIs(t, err, credentials.ErrNoClient)
			_, err = s.Credentials.ConnectOptionFor(t.Context(), org, notion.ID)
			require.ErrorIs(t, err, credentials.ErrNoClient)
		}))
	})
}

func TestConfigInvalidCredentialKeyset(t *testing.T) {
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "test.db")
	for name, value := range map[string]string{
		"not base64":     "n0t-base64-5ecret!!",
		"not a keyset":   base64.StdEncoding.EncodeToString([]byte(`{"5ecret":"value"}`)),
		"empty":          "",
		"32-byte secret": base64.StdEncoding.EncodeToString(encrypt.TestKey),
	} {
		t.Run(name, func(t *testing.T) {
			// The last value of a repeated flag wins.
			flags := append(testFlags(t, dsn), "--credential_keyset="+value)
			err := buildServices(t, flags, func(*services.Services) {
				t.Fatal("services built with an invalid keyset")
			})
			require.Error(t, err)
			require.Contains(t, err.Error(), "credential_keyset")
			if value != "" {
				require.NotContains(t, err.Error(), value)
			}
		})
	}
}

// freePort reserves an ephemeral port and returns it, so the test server binds
// somewhere unused rather than a hardcoded port that could collide.
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "localhost:0")
	require.NoError(t, err)
	require.NoError(t, l.Close())
	_, port, err := net.SplitHostPort(l.Addr().String())
	require.NoError(t, err)
	return port
}

// uiPublicDir returns a public dir holding the minimal Vite manifest that
// webui.New needs to start in production mode, so the test doesn't depend on a
// built pear-pages.
func uiPublicDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	manifestDir := filepath.Join(dir, "ui", ".vite")
	require.NoError(t, os.MkdirAll(manifestDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(manifestDir, "manifest.json"),
		[]byte(`{"src/main.tsx":{"file":"assets/main.js"}}`),
		0o600,
	))
	return dir
}

// requireUIMounted checks that the browser routes reach the Laravel Kernel
// rather than a static file handler or nothing.
func requireUIMounted(t *testing.T, port string) {
	t.Helper()
	base := "http://localhost:" + port

	// An authorize request with no parameters is rejected by the handler, which
	// is only possible if the route is mounted (a 404 or 405 means it isn't).
	resp, err := http.Get(base + "/oauth/authorize")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.GreaterOrEqual(t, resp.StatusCode, 400)
	require.Less(t, resp.StatusCode, 500)
	require.NotEqual(t, http.StatusNotFound, resp.StatusCode)
	require.NotEqual(t, http.StatusMethodNotAllowed, resp.StatusCode)

	// The MCP server owns the /mcp/ prefix, so these exact routes must be
	// mounted ahead of it. A request that reaches fosite gets its invalid_client
	// JSON error; behind the prefix it is the MCP server's 404.
	resp, err = http.Get(base + "/mcp/oauth/authorize")
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, string(body))
	require.Contains(t, string(body), "invalid_client")

	for _, page := range []string{"", "/account", "/member", "/create-group", "/consent"} {
		resp, err = http.Get(base + "/ui/authorize" + page + "?request=nope")
		require.NoError(t, err)
		body, err = io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, page)
		require.Contains(t, string(body), `"component":"Error"`, page)
	}

	// Each form is mounted, and refused only because it isn't from a page of
	// pear's.
	for _, form := range []string{
		"/account", "/member", "/create-group", "/consent", "/consent/deny", "/consent/credential",
	} {
		resp, err = http.Post(
			base+"/ui/authorize"+form, "application/json", strings.NewReader("{}"),
		)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusForbidden, resp.StatusCode, form)
	}
}
