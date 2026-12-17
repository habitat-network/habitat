// Package mcp is the credentials provider for an org's MCP servers: a member's
// OAuth sign-in to a server (the MCP authorization spec,
// https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization),
// or a personal access token they paste.
//
// An integration holds the server's discovered OAuth endpoints in its Config
// (see helpers.MCPOAuthEndpoints), the OAuth client ID, and the client secret
// in Secret as the CBOR map {"client_secret": ...} that helpers.OAuth2 reads;
// no secret means a public client. A connection's params name the server in
// "url". Credential.Data is the CBOR encoding of helpers.OAuth2Token.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/fxamacker/cbor/v2"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
)

// ID is the provider ID.
const ID credentials.ProviderID = "mcp"

// tokenField is the form field of a personal access token.
const tokenField = "token"

// maxTokenResponseBytes bounds the token endpoint response body read.
const maxTokenResponseBytes = 1 << 20

type provider struct{}

// New returns the mcp provider.
func New() credentials.Provider { return provider{} }

func (provider) ID() credentials.ProviderID { return ID }

// Hosts is the hostname (port ignored, as HostRule.Matches ignores it) of the connection's "url" param. Private and loopback
// hosts are allowed: only internal consumers use these connections.
func (provider) Hosts(params, _ credentials.Params) ([]credentials.HostRule, error) {
	u, err := url.Parse(params["url"])
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, errors.New("mcp: url must be an absolute http or https URL")
	}
	return []credentials.HostRule{credentials.HostRule(u.Hostname())}, nil
}

// Authorize sets "Authorization: <type> <access token>".
func (provider) Authorize(req *http.Request, src credentials.Source) error {
	t, err := decodeToken(src.Credential)
	if err != nil {
		return err
	}
	if t.AccessToken == "" {
		return errors.New("mcp: credential has no access token")
	}
	req.Header.Set("Authorization", tokenType(t.TokenType)+" "+t.AccessToken)
	return nil
}

// tokenType normalises a token type as oauth2.Token.Type does.
func tokenType(t string) string {
	return (&oauth2.Token{TokenType: t}).Type()
}

func decodeToken(c credentials.Credential) (helpers.OAuth2Token, error) {
	var t helpers.OAuth2Token
	if err := cbor.Unmarshal(c.Data, &t); err != nil {
		return helpers.OAuth2Token{}, errors.New("mcp: credential data is not an OAuth2Token")
	}
	return t, nil
}

// settings is an integration's OAuth endpoints and client.
type settings struct {
	ep  helpers.MCPOAuthEndpoints
	cfg *oauth2.Config
}

func newSettings(in credentials.IntegrationConfig, redirectURI string) (settings, error) {
	ep, err := helpers.MCPOAuthEndpointsFrom(in.Config)
	if err != nil {
		return settings{}, err
	}
	if ep.AuthURL == "" || ep.TokenURL == "" {
		return settings{}, errors.New("mcp: integration has no oauth endpoints")
	}
	cfg := &oauth2.Config{
		ClientID: in.ClientID,
		Endpoint: oauth2.Endpoint{
			AuthURL: ep.AuthURL, TokenURL: ep.TokenURL, AuthStyle: ep.AuthStyle,
		},
		RedirectURL: redirectURI,
		Scopes:      in.Scopes,
	}
	if len(in.Secret) > 0 {
		var m map[string]string
		if err := cbor.Unmarshal(in.Secret, &m); err != nil {
			return settings{}, errors.New("mcp: integration secret is not a CBOR map")
		}
		cfg.ClientSecret = m["client_secret"]
	}
	return settings{ep: ep, cfg: cfg}, nil
}

type flow struct {
	Verifier string `cbor:"verifier"`
}

// Begin returns the authorization URL, binding the request to the state and a
// PKCE verifier kept in the flow bytes.
//
// access_type=offline and prompt=consent ask for a refresh token from servers
// like Google's that don't use the offline_access scope: they only issue one
// on the first consent, or when consent is forced. Servers that don't know
// these parameters ignore them.
func (provider) Begin(_ context.Context, in credentials.BeginInput) (string, []byte, error) {
	st, err := newSettings(in.Integration, in.RedirectURI)
	if err != nil {
		return "", nil, err
	}
	verifier := oauth2.GenerateVerifier()
	data, err := cbor.Marshal(flow{Verifier: verifier})
	if err != nil {
		return "", nil, err
	}
	u := st.cfg.AuthCodeURL(
		in.State,
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("resource", st.ep.Resource),
		oauth2.AccessTypeOffline,
		oauth2.ApprovalForce,
	)
	return u, data, nil
}

// Complete checks the callback's issuer (RFC 9207), then exchanges its code
// for tokens.
func (provider) Complete(
	ctx context.Context,
	in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	st, err := newSettings(in.Integration, in.RedirectURI)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	if code := in.Callback.Get("error"); code != "" {
		if !credentials.ValidOAuth2ErrorCode(code) {
			code = "unrecognized"
		}
		return credentials.Credential{}, nil, &credentials.OAuth2Error{Code: code}
	}
	if err := st.checkIssuer(in.Callback.Get("iss")); err != nil {
		return credentials.Credential{}, nil, err
	}
	code := in.Callback.Get("code")
	if code == "" {
		return credentials.Credential{}, nil, errors.New("mcp: callback has no code")
	}
	var f flow
	if err := cbor.Unmarshal(in.Flow, &f); err != nil || f.Verifier == "" {
		return credentials.Credential{}, nil, errors.New("mcp: flow has no PKCE verifier")
	}
	if in.Client != nil {
		ctx = context.WithValue(ctx, oauth2.HTTPClient, in.Client)
	}
	tok, err := st.cfg.Exchange(ctx, code,
		oauth2.VerifierOption(f.Verifier),
		oauth2.SetAuthURLParam("resource", st.ep.Resource),
	)
	if err != nil {
		return credentials.Credential{}, nil, scrub(err)
	}
	cred, err := credentialFromToken(tok, "")
	return cred, nil, err
}

// checkIssuer validates the iss parameter of an authorization response (RFC
// 9207).
func (st settings) checkIssuer(iss string) error {
	if iss == "" {
		if st.ep.IssParameterSupported {
			return errors.New("mcp: authorization response is missing iss")
		}
		return nil
	}
	if iss != st.ep.Issuer {
		return fmt.Errorf("mcp: authorization response issuer %q isn't %q", iss, st.ep.Issuer)
	}
	return nil
}

// Refresh redeems the refresh token. It's done by hand, rather than through
// oauth2.TokenSource, because the MCP spec requires the resource parameter on
// every token request, which oauth2 can't add to refreshes. It keeps the old
// refresh token when the response omits one, and wraps
// credentials.ErrReauthRequired on invalid_grant.
func (provider) Refresh(
	ctx context.Context,
	client *http.Client,
	src credentials.Source,
) (credentials.Credential, error) {
	old, err := decodeToken(src.Credential)
	if err != nil {
		return credentials.Credential{}, err
	}
	if old.RefreshToken == "" {
		return credentials.Credential{}, fmt.Errorf(
			"mcp: no refresh token: %w", credentials.ErrReauthRequired)
	}
	st, err := newSettings(src.Integration, "")
	if err != nil {
		return credentials.Credential{}, err
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {old.RefreshToken},
		"resource":      {st.ep.Resource},
	}
	inHeader := st.ep.AuthStyle == oauth2.AuthStyleInHeader
	if !inHeader {
		form.Set("client_id", st.cfg.ClientID)
		if st.cfg.ClientSecret != "" {
			form.Set("client_secret", st.cfg.ClientSecret)
		}
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, st.ep.TokenURL, bytes.NewBufferString(form.Encode()),
	)
	if err != nil {
		return credentials.Credential{}, fmt.Errorf("mcp: build refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if inHeader {
		req.SetBasicAuth(url.QueryEscape(st.cfg.ClientID), url.QueryEscape(st.cfg.ClientSecret))
	}
	resp, err := client.Do(req)
	if err != nil {
		// The error is the transport's, which names the token URL and not the
		// request body.
		return credentials.Credential{}, fmt.Errorf("mcp: refresh token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes))
	if err != nil {
		return credentials.Credential{}, fmt.Errorf("mcp: read refresh response: %w", err)
	}
	var tr struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	// An error body is JSON too, so decode before checking the status.
	_ = json.Unmarshal(body, &tr)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		code := tr.Error
		if !credentials.ValidOAuth2ErrorCode(code) {
			code = ""
		}
		oe := &credentials.OAuth2Error{Code: code, StatusCode: resp.StatusCode}
		if code == "invalid_grant" {
			return credentials.Credential{}, fmt.Errorf("%w: %w", credentials.ErrReauthRequired, oe)
		}
		return credentials.Credential{}, oe
	}
	if tr.AccessToken == "" {
		return credentials.Credential{}, errors.New("mcp: refresh response has no access_token")
	}
	tok := &oauth2.Token{
		AccessToken:  tr.AccessToken,
		TokenType:    tr.TokenType,
		RefreshToken: tr.RefreshToken,
	}
	if tr.ExpiresIn > 0 {
		tok.Expiry = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
	return credentialFromToken(tok, old.RefreshToken)
}

// Fields is a personal access token, for servers that don't use OAuth.
func (provider) Fields() []credentials.Field {
	return []credentials.Field{{Name: tokenField, Label: "Access token", Secret: true}}
}

// Submit stores the token as a bearer token that doesn't expire.
func (provider) Submit(
	_ context.Context,
	values map[string]string,
	_ credentials.IntegrationConfig,
) (credentials.Credential, credentials.Params, error) {
	token := values[tokenField]
	if token == "" {
		return credentials.Credential{}, nil, errors.New("mcp: access token is required")
	}
	data, err := cbor.Marshal(helpers.OAuth2Token{AccessToken: token, TokenType: "Bearer"})
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	return credentials.Credential{Data: data}, nil, nil
}

func credentialFromToken(tok *oauth2.Token, oldRefresh string) (credentials.Credential, error) {
	rt := tok.RefreshToken
	if rt == "" {
		// The authorization server didn't rotate it, so it's still good.
		rt = oldRefresh
	}
	data, err := cbor.Marshal(helpers.OAuth2Token{
		AccessToken:  tok.AccessToken,
		TokenType:    tok.Type(),
		RefreshToken: rt,
	})
	if err != nil {
		return credentials.Credential{}, err
	}
	return credentials.Credential{Data: data, ExpiresAt: tok.Expiry}, nil
}

// scrub replaces an error from the oauth2 package, whose text can include the
// response body, with one carrying only the error code. A cancelled context
// stays detectable.
func scrub(err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		code := re.ErrorCode
		if !credentials.ValidOAuth2ErrorCode(code) {
			code = ""
		}
		status := 0
		if re.Response != nil {
			status = re.Response.StatusCode
		}
		return &credentials.OAuth2Error{Code: code, StatusCode: status}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("mcp: token request failed: %w", context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("mcp: token request failed: %w", context.DeadlineExceeded)
	}
	return &credentials.OAuth2Error{}
}
