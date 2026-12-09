package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// AuthConfig is what Authorize needs to get a group session for an org.
type AuthConfig struct {
	Pear    string           // pear origin
	OrgDID  string           // the org to act as
	Scope   string           // see Scope
	Open    func(url string) // shows the authorize URL to the person
	Timeout time.Duration    // how long to wait for the person to approve
	HTTP    *http.Client
}

// maxClientIDBytes is the longest client id pear will issue a group-session
// token to: it files the grant under a record key (512 characters at most)
// that is the base64url of the client id. A localhost client carries its
// whole scope in its client id, so the scope has to be short.
const maxClientIDBytes = 384

// Scope is what the seeder asks for: reading and writing records in the
// org's spaces, and creating and managing those spaces. It is
// space-separated, as OAuth scopes are.
//
// It names every space type rather than the seeder's five: one space: scope
// per type does not fit in a client id pear accepts (see maxClientIDBytes).
// The session is still limited to the org's own spaces and to what the
// approving member's roles allow, and it cannot delete records or spaces.
// The relationship calls need no scope of their own.
func Scope(orgDID string) string {
	return "atproto space:*?authority=" + orgDID +
		// The collection must be explicit: a wildcard type has no declared
		// collections to fall back on, and would grant no writes.
		"&collection=*" +
		"&action=read&action=create&action=update" +
		"&manage=create&manage=update"
}

type authServerMetadata struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	PAREndpoint           string `json:"pushed_authorization_request_endpoint"`
}

type callbackResult struct {
	code string
	err  error
}

// Authorize runs the atproto OAuth code flow with PKCE as a localhost
// client, and returns the access token of a group session for cfg.OrgDID.
// A member of the org with the needed roles approves it in a browser. The
// token is only returned, never stored.
func Authorize(ctx context.Context, cfg AuthConfig) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	var meta authServerMetadata
	if err := getJSON(
		ctx,
		cfg.HTTP,
		cfg.Pear+"/.well-known/oauth-authorization-server",
		&meta,
	); err != nil {
		return "", fmt.Errorf("reading pear's OAuth metadata: %w", err)
	}
	if meta.AuthorizationEndpoint == "" || meta.TokenEndpoint == "" || meta.PAREndpoint == "" {
		return "", errors.New("pear's OAuth metadata is missing an endpoint")
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("listening for the OAuth redirect: %w", err)
	}
	redirectURI := fmt.Sprintf("http://%s/callback", listener.Addr())
	// The atproto localhost client id: no metadata document, the redirect
	// URI and scope are declared in its query.
	clientID := "http://localhost?" + url.Values{
		"redirect_uri": {redirectURI},
		"scope":        {cfg.Scope},
	}.Encode()
	if len(clientID) > maxClientIDBytes {
		_ = listener.Close()
		return "", fmt.Errorf(
			"the OAuth client id is %d bytes; pear accepts at most %d (shorten the scope)",
			len(clientID), maxClientIDBytes,
		)
	}
	state, verifier := randomToken(), randomToken()
	challenge := sha256.Sum256([]byte(verifier))

	results := make(chan callbackResult, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		result := readCallback(r.URL.Query(), state)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if result.err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, "<p>Authorization failed: %s</p><p>You can close this tab.</p>",
				html.EscapeString(result.err.Error()))
		} else {
			_, _ = fmt.Fprint(w, "<p>You can close this tab and go back to the terminal.</p>")
		}
		select {
		case results <- result:
		default: // a repeated callback; the first one counts
		}
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	var pushed struct {
		RequestURI string `json:"request_uri"`
	}
	err = postForm(ctx, cfg.HTTP, meta.PAREndpoint, url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"scope":                 {cfg.Scope},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"login_hint":            {cfg.OrgDID},
	}, &pushed)
	if err != nil {
		return "", fmt.Errorf("pushing the authorization request: %w", err)
	}
	if pushed.RequestURI == "" {
		return "", errors.New("pear returned no request_uri for the authorization request")
	}

	cfg.Open(meta.AuthorizationEndpoint + "?" + url.Values{
		"client_id":   {clientID},
		"request_uri": {pushed.RequestURI},
	}.Encode())

	var result callbackResult
	select {
	case result = <-results:
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf(
				"timed out after %s waiting for approval in the browser",
				cfg.Timeout,
			)
		}
		return "", ctx.Err()
	}
	if result.err != nil {
		return "", result.err
	}

	var token struct {
		AccessToken string `json:"access_token"`
	}
	err = postForm(ctx, cfg.HTTP, meta.TokenEndpoint, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {result.code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	}, &token)
	if err != nil {
		return "", fmt.Errorf("exchanging the authorization code: %w", err)
	}
	if token.AccessToken == "" {
		return "", errors.New("pear returned no access token")
	}
	return token.AccessToken, nil
}

// readCallback checks the redirect back from pear: the state must be ours,
// and an error (such as access_denied) is surfaced.
func readCallback(q url.Values, state string) callbackResult {
	switch {
	case q.Get("state") != state:
		return callbackResult{err: errors.New(
			"the redirect's state does not match this authorization request")}
	case q.Get("error") != "":
		msg := q.Get("error")
		if desc := q.Get("error_description"); desc != "" {
			msg += ": " + desc
		}
		return callbackResult{err: fmt.Errorf("authorization was not granted: %s", msg)}
	case q.Get("code") == "":
		return callbackResult{err: errors.New("the redirect carried no authorization code")}
	}
	return callbackResult{code: q.Get("code")}
}

func randomToken() string {
	b := make([]byte, 32)
	// crypto/rand.Read never fails.
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func getJSON(ctx context.Context, hc *http.Client, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return err
	}
	return doJSON(hc, req, out)
}

func postForm(ctx context.Context, hc *http.Client, u string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		u,
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return doJSON(hc, req, out)
}

func doJSON(hc *http.Client, req *http.Request, out any) error {
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var oauthErr struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
			Message     string `json:"message"`
		}
		_ = json.Unmarshal(body, &oauthErr)
		detail := strings.TrimSpace(oauthErr.Description + " " + oauthErr.Message)
		if oauthErr.Error == "" {
			return fmt.Errorf("%s: %s", req.URL.Path, resp.Status)
		}
		return fmt.Errorf("%s: %s %s: %s", req.URL.Path, resp.Status, oauthErr.Error, detail)
	}
	return json.Unmarshal(body, out)
}
