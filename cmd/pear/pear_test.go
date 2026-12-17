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
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/stretchr/testify/require"
	tc "github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/urfave/cli/v3"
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

	// The secret flags are base64-decoded by encrypt.ParseKey, so pass the
	// encoded form of the 32-byte test key rather than the raw bytes.
	key := base64.StdEncoding.EncodeToString(encrypt.TestKey)
	signingKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	flags := []string{
		"--domain=localhost",
		"--db=" + dbDSN,
		"--port=" + port,
		"--pds_cred_encrypt_key=" + key,
		"--oauth_server_secret=" + key,
		"--oauth_client_secret=" + key,
		"--space_signing_key=" + signingKey.Multibase(),
		"--ui_public_dir=" + uiPublicDir(t),
	}

	// Deploys run pear migrate before pear serve, which doesn't migrate.
	migrate := &cli.Command{Flags: getFlags(), Commands: commands()}
	require.NoError(t, migrate.Run(ctx, append([]string{"pear", "migrate"}, flags...)))

	cmd := &cli.Command{Flags: getFlags(), Commands: commands()}
	args := append([]string{"pear", "serve"}, flags...)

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

	resp, err = http.Get(base + "/ui/login/consent?request=nope")
	require.NoError(t, err)
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Contains(t, string(body), `"component":"Error"`)
}
