package bridge_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/source"
)

// The host's error types are what the requester's verdicts become.
var _ source.ErrorMapper = bridge.SourceErrors{}

// fetch sends one GET through a requester using SourceErrors and the kit's
// limiter, to a server answering status with header.
func fetch(ctx context.Context, t *testing.T, k *bridge.Kit, status int, header ...string) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	classifier, err := source.NewClassifier(source.DefaultRules()...)
	require.NoError(t, err)
	r := &source.Requester{
		Client:      srv.Client(),
		Classifier:  classifier,
		Budget:      k.Limiter(),
		Errors:      bridge.SourceErrors{},
		MaxAttempts: 1,
	}
	//nolint:bodyclose // Do has read the body and replaced it with a reader over bytes
	_, _, _, err = r.Do(ctx, func(ctx context.Context) (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/x", http.NoBody)
	})
	return err
}

func TestSourceErrorsOutcome(t *testing.T) {
	t.Run("transient snoozes", func(t *testing.T) {
		h := newHarness(t, newAllStub)
		h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
			return fetch(ctx, t, k, http.StatusServiceUnavailable, "Retry-After", "120")
		}
		err := h.run(bridge.AccessArgs{Connection: h.env.Conn.ID})
		require.InDelta(t, 120*time.Second, snoozedFor(t, err), float64(5*time.Second))
		require.False(t, h.conn(h.env.Conn.ID).Suspended)
	})
	t.Run("credentials suspend", func(t *testing.T) {
		h := newHarness(t, newAllStub)
		h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
			return fetch(ctx, t, k, http.StatusUnauthorized)
		}
		requireCancelled(t, h.run(bridge.AccessArgs{Connection: h.env.Conn.ID}))
		conn := h.conn(h.env.Conn.ID)
		require.True(t, conn.Suspended)
		require.Equal(t, bridge.SuspendReasonCredentials, conn.SuspendReason)
	})
	t.Run("config suspends with the rule as reason", func(t *testing.T) {
		h := newHarness(t, newAllStub)
		h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
			return fetch(ctx, t, k, http.StatusForbidden)
		}
		requireCancelled(t, h.run(bridge.AccessArgs{Connection: h.env.Conn.ID}))
		conn := h.conn(h.env.Conn.ID)
		require.True(t, conn.Suspended)
		require.Equal(t, "forbidden", conn.SuspendReason)
	})
	t.Run("fenced wins", func(t *testing.T) {
		h := newHarness(t, newAllStub)
		h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
			return fmt.Errorf("%w: %w", bridge.ErrFenced, fetch(ctx, t, k, http.StatusUnauthorized))
		}
		requireCancelled(t, h.run(bridge.AccessArgs{Connection: h.env.Conn.ID}))
		require.False(t, h.conn(h.env.Conn.ID).Suspended)
	})
}
