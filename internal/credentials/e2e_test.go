package credentials_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// oauthProvider is a provider built on the OAuth2 helper whose host is a
// connection parameter.
type oauthProvider struct{ helpers.OAuth2 }

func (oauthProvider) ID() credentials.ProviderID { return "oauth" }

func (oauthProvider) Hosts(
	params credentials.Params,
	_ credentials.Params,
) ([]credentials.HostRule, error) {
	return []credentials.HostRule{credentials.HostRule(params["host"])}, nil
}

// oauthSource is a source's token endpoint and API.
type oauthSource struct {
	failRefresh atomic.Bool
	apiAuth     atomic.Value
}

func (o *oauthSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/token":
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("grant_type") == "refresh_token" && o.failRefresh.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w,
				`{"error":"invalid_client","error_description":"client rt-1 unknown"}`)
			return
		}
		if r.PostForm.Get("grant_type") == "authorization_code" &&
			r.PostForm.Get("code") != "good" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at-1", "token_type": "Bearer",
			"refresh_token": "rt-1", "expires_in": 3600,
		})
	case "/api":
		o.apiAuth.Store(r.Header.Get("Authorization"))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestOAuth2ConnectGrantUseAudit runs a real helper provider through
// connect, grant, use through the transport, the audit trail, and a failed
// refresh whose OAuth code reaches the connection.
func TestOAuth2ConnectGrantUseAudit(t *testing.T) {
	source := &oauthSource{}
	ts, _ := newServer(t, source.ServeHTTP)
	reg, err := credentials.NewRegistry(oauthProvider{helpers.OAuth2{
		AuthURL: ts.URL + "/authorize", TokenURL: ts.URL + "/token", PKCE: true,
	}})
	require.NoError(t, err)
	s := newStoreWithRegistry(t, reg, credentials.WithHTTPClients(ts.Client(), ts.Client()))
	ctx := t.Context()

	integ, err := s.PutIntegration(ctx, orgA, credentials.NewIntegration{
		Provider: "oauth", Name: "app", ClientID: "cid", Actor: alice,
	})
	require.NoError(t, err)
	authURL, err := s.StartConnection(ctx, credentials.ConnectInput{
		Org: orgA, Provider: "oauth", Integration: integ.ID, Name: "src",
		Params: credentials.Params{"host": "127.0.0.1"}, Actor: alice,
	}, "https://pear.example.com/callback")
	require.NoError(t, err)
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	state := u.Query().Get("state")

	conn, err := s.CompleteConnection(ctx, alice, state, url.Values{
		"code": {"good"}, "state": {state},
	})
	require.NoError(t, err)
	require.Equal(t, credentials.Params{"host": "127.0.0.1"}, conn.Params)
	require.False(t, conn.ExpiresAt.IsZero())

	require.NoError(t, s.Grant(ctx, orgA, conn.ID, credentials.ConsumerLLMGateway,
		[]credentials.Action{credentials.ActionProxy}, alice))
	rt, err := s.Transport(ctx, use(orgA, conn.ID, credentials.ConsumerLLMGateway))
	require.NoError(t, err)
	resp, err := roundTrip(t, rt, newRequest(t, http.MethodGet, ts.URL+"/api", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "Bearer at-1", source.apiAuth.Load())

	require.NoError(t, s.Flush(ctx))
	evs, err := s.ListEvents(ctx, orgA, "", 0, time.Time{})
	require.NoError(t, err)
	var actions []string
	for _, ev := range evs {
		actions = append(actions, ev.Action)
	}
	require.ElementsMatch(t,
		[]string{"integration_create", "connect", "grant", "proxy"}, actions)

	// The source rejects the client on refresh: its code is recorded, its
	// text is not.
	source.failRefresh.Store(true)
	_, _, err = s.Fresh(ctx, orgA, conn.ID, true)
	require.NoError(t, err)
	got, err := s.GetConnection(ctx, orgA, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "oauth2:invalid_client", got.LastRefreshError)
	require.Equal(t, credentials.StatusActive, got.Status)
}
