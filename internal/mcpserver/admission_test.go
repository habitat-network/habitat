package mcpserver

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// testBase is the base MCP audience of the servers tests build.
const testBase = "https://habitat.example" + Path

// audienceTokens is fakeTokens for tokens with the given audience.
type audienceTokens struct {
	fakeTokens
	audience []string
}

func (f audienceTokens) TokenAudience(string) []string { return f.audience }

// panickingTokens is fakeTokens for tokens whose audience can't be read.
type panickingTokens struct{ fakeTokens }

func (panickingTokens) TokenAudience(string) []string { panic("bad token") }

// countingDirectory counts the lookups made of the directory it wraps.
type countingDirectory struct {
	identity.Directory
	lookups atomic.Int64
}

func (d *countingDirectory) Lookup(
	ctx context.Context, id syntax.AtIdentifier,
) (*identity.Identity, error) {
	d.lookups.Add(1)
	return d.Directory.Lookup(ctx, id)
}

// slowDirectory answers once release is closed, or fails when ctx ends first.
type slowDirectory struct {
	identity.Directory
	release chan struct{}
}

func (d slowDirectory) Lookup(
	ctx context.Context, id syntax.AtIdentifier,
) (*identity.Identity, error) {
	select {
	case <-d.release:
		return d.Directory.Lookup(ctx, id)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestMCPAdmission(t *testing.T) {
	const (
		org   = testBase + "/did:plc:org"
		other = testBase + "/did:plc:other"
	)
	tests := []struct {
		name     string
		audience []string
		want     error
		// asks is whether the answer depends on whose the path's handle is.
		asks bool
	}{
		{name: "base", audience: []string{testBase}},
		{name: "this org", audience: []string{org}, asks: true},
		{name: "another org", audience: []string{other}, want: errOtherOrg, asks: true},
		{
			name:     "another server",
			audience: []string{"https://other.example/mcp"},
			want:     errNoMCPAudience,
		},
		{name: "none", want: errNoMCPAudience},
		{name: "base among others", audience: []string{other, testBase}},
		{name: "this org among others", audience: []string{other, org}, asks: true},
		{
			name:     "another org and another server",
			audience: []string{"https://other.example/mcp", other},
			want:     errOtherOrg,
			asks:     true,
		},
		{
			name: "only starts like the base",
			audience: []string{
				testBase + "x", testBase + "x/did:plc:org", testBase + "/",
			},
			want: errNoMCPAudience,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := &countingDirectory{Directory: newTestDirectory()}
			a := admission{base: testBase, dir: dir}

			require.ErrorIs(t, a.check(t.Context(), tt.audience, testOrg.AtIdentifier()), tt.want)
			require.Zero(t, dir.lookups.Load(), "a DID needs no lookup")

			require.ErrorIs(
				t, a.check(t.Context(), tt.audience, testOrgHandle.AtIdentifier()), tt.want,
			)
			require.Equal(t, tt.asks, dir.lookups.Load() > 0)
		})
	}

	t.Run("unknown handle", func(t *testing.T) {
		a := admission{base: testBase, dir: newTestDirectory()}
		err := a.check(
			t.Context(), []string{org}, syntax.Handle("gone.example.com").AtIdentifier(),
		)
		require.ErrorIs(t, err, identity.ErrHandleNotFound)
		require.NotErrorIs(t, err, errOtherOrg)
		require.NotErrorIs(t, err, errNoMCPAudience)
	})
}

// logBuffer can be read while a server is still logging to it.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLogs returns what is logged during the test.
func captureLogs(t *testing.T) *logBuffer {
	t.Helper()
	logs := &logBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return logs
}

// refusals returns mcp.admission.refused by its reason attribute.
func refusals(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	counts := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "mcp.admission.refused" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				attrs := attrMap(dp.Attributes.ToSlice())
				require.Len(t, attrs, 1)
				counts[attrs["reason"]] += dp.Value
			}
		}
	}
	return counts
}

func TestMCPAdmissionReport(t *testing.T) {
	const caller = "did:plc:caller"
	otherOrg := []string{testBase + "/did:plc:other"}
	thisOrg := []string{testBase + "/did:plc:org"}

	tests := []struct {
		name   string
		tokens TokenVerifier
		org    syntax.AtIdentifier
		counts map[string]int64
		log    []string // empty when nothing is logged
	}{
		{
			name:   "admitted",
			tokens: audienceTokens{audience: thisOrg},
			org:    testOrgHandle.AtIdentifier(),
			counts: map[string]int64{},
		},
		{
			name:   "no audience",
			tokens: audienceTokens{},
			org:    testOrgHandle.AtIdentifier(),
			counts: map[string]int64{"no_scope": 1},
			log: []string{
				"level=WARN", `msg="mcp: token would be refused"`,
				"reason=no_scope", "org=org.example.com",
			},
		},
		{
			name:   "another org",
			tokens: audienceTokens{audience: otherOrg},
			org:    testOrgHandle.AtIdentifier(),
			counts: map[string]int64{"other_org": 1},
			log: []string{
				"level=WARN", `msg="mcp: token would be refused"`,
				"reason=other_org", "org=org.example.com",
			},
		},
		{
			name:   "unknown handle",
			tokens: audienceTokens{audience: otherOrg},
			org:    syntax.Handle("gone.example.com").AtIdentifier(),
			counts: map[string]int64{},
			log: []string{
				"level=WARN", `msg="mcp: token couldn't be checked"`, "org=gone.example.com",
			},
		},
		{
			name:   "panic",
			tokens: panickingTokens{},
			org:    testOrgHandle.AtIdentifier(),
			counts: map[string]int64{},
			log: []string{
				`msg="mcp: token couldn't be checked"`, "bad token",
				"panickingTokens.TokenAudience", // from the stack
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			reader := sdkmetric.NewManualReader()
			meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
			synctest.Test(t, func(t *testing.T) {
				a := newAdmission("https://habitat.example", newTestDirectory(), meter)
				info, err := verifyToken(tt.tokens, a, tt.org)(t.Context(), caller, nil)
				require.NoError(t, err)
				require.Equal(t, caller, info.UserID)
				synctest.Wait()
			})
			require.Equal(t, tt.counts, refusals(t, reader))
			if len(tt.log) == 0 {
				require.Empty(t, logs.String())
			}
			for _, want := range tt.log {
				require.Contains(t, logs.String(), want)
			}
			// Neither the token, which is also its DID, nor its audience.
			require.NotContains(t, logs.String(), "did:")
		})
	}

	t.Run("invalid tokens aren't counted", func(t *testing.T) {
		captureLogs(t)
		reader := sdkmetric.NewManualReader()
		meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
		synctest.Test(t, func(t *testing.T) {
			a := newAdmission("https://habitat.example", newTestDirectory(), meter)
			verify := verifyToken(audienceTokens{}, a, testOrg.AtIdentifier())
			_, err := verify(t.Context(), "invalid", nil)
			require.Error(t, err)
			synctest.Wait()
		})
		require.Empty(t, refusals(t, reader))
	})

	t.Run("a slow lookup doesn't hold up the request", func(t *testing.T) {
		captureLogs(t)
		reader := sdkmetric.NewManualReader()
		meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
		synctest.Test(t, func(t *testing.T) {
			dir := slowDirectory{Directory: newTestDirectory(), release: make(chan struct{})}
			a := newAdmission("https://habitat.example", dir, meter)
			ctx, finish := context.WithCancel(t.Context())
			verify := verifyToken(
				audienceTokens{audience: otherOrg}, a, testOrgHandle.AtIdentifier(),
			)
			_, err := verify(ctx, caller, nil)
			require.NoError(t, err)

			// The request ends, and its token is still counted.
			finish()
			synctest.Wait()
			close(dir.release)
			synctest.Wait()
		})
		require.Equal(t, map[string]int64{"other_org": 1}, refusals(t, reader))
	})

	t.Run("only so many lookups run at once", func(t *testing.T) {
		const limit = 8
		logs := captureLogs(t)
		reader := sdkmetric.NewManualReader()
		meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			free := sync.OnceFunc(func() { close(release) })
			defer free()
			dir := &countingDirectory{
				Directory: slowDirectory{Directory: newTestDirectory(), release: release},
			}
			a := newAdmission("https://habitat.example", dir, meter)
			present := func(audience []string, org syntax.AtIdentifier) {
				t.Helper()
				verify := verifyToken(audienceTokens{audience: audience}, a, org)
				_, err := verify(t.Context(), caller, nil)
				require.NoError(t, err)
				synctest.Wait()
			}

			for range limit {
				present(otherOrg, testOrgHandle.AtIdentifier())
			}
			require.EqualValues(t, limit, dir.lookups.Load())
			require.Empty(t, logs.String())

			// One more isn't checked, and isn't counted as refused.
			present(otherOrg, testOrgHandle.AtIdentifier())
			require.EqualValues(t, limit, dir.lookups.Load())
			require.Contains(t, logs.String(), `msg="mcp: token couldn't be checked"`)
			require.Empty(t, refusals(t, reader))

			// Checks that need no lookup still run.
			present(nil, testOrgHandle.AtIdentifier())
			present(otherOrg, testOrg.AtIdentifier())
			require.Equal(
				t, map[string]int64{"no_scope": 1, "other_org": 1}, refusals(t, reader),
			)

			// Lookups that end make room for others.
			free()
			synctest.Wait()
			present(otherOrg, testOrgHandle.AtIdentifier())
			require.EqualValues(t, limit+1, dir.lookups.Load())
			require.Equal(
				t, map[string]int64{"no_scope": 1, "other_org": 1 + limit + 1}, refusals(t, reader),
			)
		})
	})
}

// A token that wasn't issued for the MCP server is logged and counted, and
// still gets through.
func TestMCPServerLogsButAdmits(t *testing.T) {
	ctx := t.Context()
	logs := captureLogs(t)
	reader := sdkmetric.NewManualReader()
	srv := New(
		audienceTokens{}, nil, nil, nil, nil,
		newTestDirectory(), "https://habitat.example", testBase,
		WithMeter(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")),
	)
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)

	session, err := connectAs(t, ctx, httpServer.URL, "did:plc:owner")
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	tools, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.NotEmpty(t, tools.Tools)

	require.Eventually(t, func() bool {
		return refusals(t, reader)["no_scope"] > 0
	}, 5*time.Second, 10*time.Millisecond)
	// Logged before it is counted.
	require.Contains(t, logs.String(),
		`level=WARN msg="mcp: token would be refused" reason=no_scope org=did:plc:org`)
}
