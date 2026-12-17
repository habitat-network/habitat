package mcpgateway

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// This file is a member's sign-in to an org's MCP server, with the client and
// endpoints of the server's credential integration (discovered by
// helpers.DiscoverMCPOAuth when the server is added). Members' tokens live in
// the token vault.

// maxTokenResponseBytes bounds the token endpoint response body pear reads.
const maxTokenResponseBytes = 1 << 20

// oauthConfig is how pear talks OAuth to an MCP server's authorization server:
// read from the server's credential integration (see store.oauthConfig).
//
// Legacy: it is also embedded in serverRow as the oauth_ columns, which rows
// added before integrations hold and new rows leave empty.
type oauthConfig struct {
	// Resource is the server's canonical resource identifier (RFC 8707),
	// sent with every authorization and token request.
	Resource string `gorm:"column:resource;not null;default:''"`
	Issuer   string `gorm:"column:issuer;not null;default:''"`
	AuthURL  string `gorm:"column:auth_url;not null;default:''"`
	TokenURL string `gorm:"column:token_url;not null;default:''"`
	// IssParameterSupported is whether the authorization server sends iss in
	// its authorization responses (RFC 9207).
	IssParameterSupported bool             `gorm:"column:iss_parameter_supported;not null;default:false"`
	Scopes                scopes           `gorm:"column:scopes;not null;default:''"`
	ClientID              string           `gorm:"column:client_id;not null;default:''"`
	AuthStyle             oauth2.AuthStyle `gorm:"column:auth_style;not null;default:0"`
	// ClientSecret is empty for a public client. It isn't a column: see
	// serverRow.OAuthClientSecretEnc.
	ClientSecret string `gorm:"-"`
}

// scopes are OAuth scopes, stored as OAuth writes them: space-separated.
type scopes []string

// GormDataType stores scopes in a string column.
func (scopes) GormDataType() string { return "string" }

// Value implements driver.Valuer.
func (s scopes) Value() (driver.Value, error) {
	return strings.Join(s, " "), nil
}

// Scan implements sql.Scanner.
func (s *scopes) Scan(src any) error {
	switch v := src.(type) {
	case string:
		*s = strings.Fields(v)
	case []byte:
		*s = strings.Fields(string(v))
	case nil:
		*s = nil
	default:
		return fmt.Errorf("scan scopes: unsupported type %T", src)
	}
	return nil
}

func (c *oauthConfig) oauth2Config(redirectURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     c.ClientID,
		ClientSecret: c.ClientSecret,
		Endpoint: oauth2.Endpoint{
			AuthURL:   c.AuthURL,
			TokenURL:  c.TokenURL,
			AuthStyle: c.AuthStyle,
		},
		RedirectURL: redirectURL,
		Scopes:      c.Scopes,
	}
}

// authorizationURL is where to send a member's browser to authorize pear with
// the server, binding the request to state and the PKCE verifier.
//
// access_type=offline and prompt=consent ask for a refresh token from servers
// like Google's that don't use the offline_access scope: they only issue one
// on the first consent, or when consent is forced. Servers that don't know
// these parameters ignore them.
func (c *oauthConfig) authorizationURL(redirectURL, state, verifier string) string {
	return c.oauth2Config(redirectURL).AuthCodeURL(
		state,
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("resource", c.Resource),
		oauth2.AccessTypeOffline,
		oauth2.ApprovalForce,
	)
}

// checkIssuer validates the iss parameter of an authorization response (RFC
// 9207).
func (c *oauthConfig) checkIssuer(iss string) error {
	if iss == "" {
		if c.IssParameterSupported {
			return fmt.Errorf("%w: authorization response is missing iss", ErrAuthorizationFailed)
		}
		return nil
	}
	if iss != c.Issuer {
		return fmt.Errorf(
			"%w: authorization response issuer %q isn't %q", ErrAuthorizationFailed, iss, c.Issuer,
		)
	}
	return nil
}

// exchange exchanges an authorization code for tokens.
func (c *oauthConfig) exchange(
	ctx context.Context,
	client *http.Client,
	redirectURL, code, verifier string,
) (*oauth2.Token, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, client)
	token, err := c.oauth2Config(redirectURL).Exchange(
		ctx, code,
		oauth2.VerifierOption(verifier),
		oauth2.SetAuthURLParam("resource", c.Resource),
	)
	var retrieveErr *oauth2.RetrieveError
	if errors.As(err, &retrieveErr) {
		return nil, fmt.Errorf("%w: %w", ErrAuthorizationFailed, err)
	} else if err != nil {
		return nil, fmt.Errorf("exchange authorization code: %w", err)
	}
	return token, nil
}

// errInvalidGrant is returned by refresh when the authorization server no
// longer honors the refresh token.
var errInvalidGrant = errors.New("refresh token rejected")

// refresh redeems refreshToken for new tokens. It's done by hand, rather than
// through oauth2.TokenSource, because the MCP spec requires the resource
// parameter on every token request, which oauth2 can't add to refreshes.
func (c *oauthConfig) refresh(
	ctx context.Context,
	client *http.Client,
	refreshToken string,
) (*oauth2.Token, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"resource":      {c.Resource},
	}
	if c.AuthStyle != oauth2.AuthStyleInHeader {
		form.Set("client_id", c.ClientID)
		if c.ClientSecret != "" {
			form.Set("client_secret", c.ClientSecret)
		}
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, c.TokenURL, bytes.NewBufferString(form.Encode()),
	)
	if err != nil {
		return nil, fmt.Errorf("build refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if c.AuthStyle == oauth2.AuthStyleInHeader {
		req.SetBasicAuth(url.QueryEscape(c.ClientID), url.QueryEscape(c.ClientSecret))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("refresh token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read refresh response: %w", err)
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
		if tr.Error == "invalid_grant" {
			return nil, errInvalidGrant
		}
		return nil, fmt.Errorf("refresh token: status %d: %s", resp.StatusCode, tr.Error)
	}
	if tr.AccessToken == "" {
		return nil, fmt.Errorf("refresh token: response has no access_token")
	}
	token := &oauth2.Token{
		AccessToken:  tr.AccessToken,
		TokenType:    tr.TokenType,
		RefreshToken: tr.RefreshToken,
	}
	if tr.ExpiresIn > 0 {
		token.Expiry = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
	if token.RefreshToken == "" {
		// The authorization server didn't rotate it, so it's still good.
		token.RefreshToken = refreshToken
	}
	return token, nil
}
