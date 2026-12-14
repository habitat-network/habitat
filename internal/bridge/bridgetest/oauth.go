package bridgetest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/bridge"
)

// Fixed client of the fake OAuth server.
const (
	OAuthClientID     = "fake-client"
	OAuthClientSecret = "fake-secret"
)

// ErrUserinfo is returned by [OAuthServer.Whoami] when the source refuses
// the token.
var ErrUserinfo = errors.New("fake source: userinfo refused the token")

// OAuthServer is the fake source's OAuth authorization server, with a
// userinfo endpoint that answers with the account the member signed in as.
// It implements [bridge.AccountLinker], so a test connector can embed it;
// the fake connector delegates to the one set with [Source.SetOAuth].
type OAuthServer struct {
	// URL is the server's origin.
	URL string

	mu     sync.Mutex
	codes  map[string]oauthGrant
	tokens map[string]string // access token -> external id
	issued []string
}

type oauthGrant struct {
	redirect, challenge, account string
}

var _ bridge.AccountLinker = (*OAuthServer)(nil)

// NewOAuthServer starts a fake OAuth server, stopped when t ends.
func NewOAuthServer(t *testing.T) *OAuthServer {
	t.Helper()
	s := &OAuthServer{codes: map[string]oauthGrant{}, tokens: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/authorize", s.handleAuthorize)
	mux.HandleFunc("/token", s.handleToken)
	mux.HandleFunc("/userinfo", s.handleUserinfo)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	s.URL = ts.URL
	return s
}

// SignIn plays the member's browser: it follows authURL, signing in to the
// source as account (an empty account makes userinfo answer with no id),
// and returns the state and code of the redirect back to the host.
func (s *OAuthServer) SignIn(t *testing.T, authURL, account string) (state, code string) {
	t.Helper()
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	q := u.Query()
	q.Set("account", account)
	u.RawQuery = q.Encode()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(u.String())
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusFound, resp.StatusCode)
	back, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	return back.Query().Get("state"), back.Query().Get("code")
}

// IssuedTokens returns every access token the server issued.
func (s *OAuthServer) IssuedTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.issued...)
}

// LinkOAuth implements [bridge.AccountLinker].
func (s *OAuthServer) LinkOAuth(context.Context, bridge.LinkEnv) (*oauth2.Config, error) {
	return &oauth2.Config{
		ClientID:     OAuthClientID,
		ClientSecret: OAuthClientSecret,
		Endpoint: oauth2.Endpoint{
			AuthURL:   s.URL + "/authorize",
			TokenURL:  s.URL + "/token",
			AuthStyle: oauth2.AuthStyleInParams,
		},
		Scopes: []string{"identify"},
	}, nil
}

// Whoami implements [bridge.AccountLinker]: it asks userinfo who the
// client's token belongs to.
func (s *OAuthServer) Whoami(
	ctx context.Context, _ bridge.LinkEnv, client *http.Client,
) (bridge.LinkedAccount, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL+"/userinfo", http.NoBody)
	if err != nil {
		return bridge.LinkedAccount{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return bridge.LinkedAccount{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return bridge.LinkedAccount{}, fmt.Errorf("%w: %s", ErrUserinfo, resp.Status)
	}
	var info struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return bridge.LinkedAccount{}, fmt.Errorf("decode userinfo: %w", err)
	}
	return bridge.LinkedAccount{ExternalID: info.ID, Name: info.Name}, nil
}

func (s *OAuthServer) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != OAuthClientID || q.Get("redirect_uri") == "" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	code := rand.Text()
	s.mu.Lock()
	s.codes[code] = oauthGrant{
		redirect:  q.Get("redirect_uri"),
		challenge: q.Get("code_challenge"),
		account:   q.Get("account"),
	}
	s.mu.Unlock()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "bad redirect uri", http.StatusBadRequest)
		return
	}
	bq := back.Query()
	bq.Set("code", code)
	bq.Set("state", q.Get("state"))
	back.RawQuery = bq.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (s *OAuthServer) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, "invalid_request")
		return
	}
	f := r.Form
	if f.Get("client_id") != OAuthClientID || f.Get("client_secret") != OAuthClientSecret {
		writeOAuthError(w, "invalid_client")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, ok := s.codes[f.Get("code")]
	delete(s.codes, f.Get("code"))
	sum := sha256.Sum256([]byte(f.Get("code_verifier")))
	if f.Get("grant_type") != "authorization_code" || !ok ||
		grant.redirect != f.Get("redirect_uri") ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != grant.challenge {
		writeOAuthError(w, "invalid_grant")
		return
	}
	token := "at-" + rand.Text()
	s.tokens[token] = grant.account
	s.issued = append(s.issued, token)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": token, "token_type": "Bearer", "expires_in": 3600,
	})
}

func (s *OAuthServer) handleUserinfo(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	account, known := s.tokens[token]
	s.mu.Unlock()
	if !ok || !known {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"id": account, "name": "Fake " + account})
}

func writeOAuthError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}
