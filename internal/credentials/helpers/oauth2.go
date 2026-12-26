// Package helpers holds the standard auth paths a source's provider embeds:
// OAuth 2 authorization code, API key, basic auth and HMAC-signed webhooks.
package helpers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/habitat-network/habitat/internal/credentials"
	"golang.org/x/oauth2"
)

// OAuth2 is the OAuth 2 authorization code flow as a credentials provider
// building block. It implements credentials.RedirectConnector, Refresher and
// TokenExporter, plus an Authorize method for Provider.
//
// The client ID comes from Client.ID. The client secret is
// Client.Secrets[ClientSecretKey]; an absent secret means a public client.
//
// Credential.Data is the CBOR encoding of OAuth2Token.
type OAuth2 struct {
	AuthURL, TokenURL string
	Scopes            []string
	AuthStyle         oauth2.AuthStyle
	AuthParams        map[string]string
	PKCE              bool
	// TokenParams, if set, reads the connection's params from the token
	// response (for example the account a token belongs to).
	TokenParams func(tok *oauth2.Token) credentials.Params
}

// OAuth2Token is the secret part of an OAuth 2 connection.
type OAuth2Token struct {
	AccessToken  string `cbor:"access_token"`
	TokenType    string `cbor:"token_type"`
	RefreshToken string `cbor:"refresh_token"`
}

// ClientSecretKey is the key of the OAuth client secret in Client.Secrets.
const ClientSecretKey = "client_secret"

// clientIDKey is the client form's field for the OAuth client ID.
const clientIDKey = "client_id"

// OAuth2ClientForm implements credentials.ClientForm for an app with a client
// ID, a client secret and any Extra values, each kept in Client.Secrets under
// its field's name.
type OAuth2ClientForm struct {
	Extra []credentials.Field
}

// Fields are the client ID, the client secret, then Extra.
func (f OAuth2ClientForm) Fields() []credentials.Field {
	return append([]credentials.Field{
		{Name: clientIDKey, Label: "Client ID"},
		{Name: ClientSecretKey, Label: "Client secret", Secret: true, Optional: true},
	}, f.Extra...)
}

// Client trims every value and requires a client ID. An empty value is left
// out of Secrets; the secrets already stored are kept in its place only while
// the client ID is unchanged.
func (f OAuth2ClientForm) Client(values map[string]string) (credentials.Client, error) {
	c := credentials.Client{Secrets: map[string]string{}}
	for _, field := range f.Fields() {
		v := strings.TrimSpace(values[field.Name])
		switch {
		case field.Name == clientIDKey:
			c.ID = v
		case v != "":
			c.Secrets[field.Name] = v
		}
	}
	if c.ID == "" {
		return credentials.Client{}, errors.New("client ID is required")
	}
	return c, nil
}

// OAuth2Error is a failure from the provider's authorization or token
// endpoint, carrying only the OAuth error code. It is the store's type, so
// the store records the code as the connection's last refresh error.
type OAuth2Error = credentials.OAuth2Error

type oauth2Flow struct {
	Verifier string `cbor:"verifier"`
}

func (o OAuth2) config(in credentials.Client, redirectURI string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     in.ID,
		ClientSecret: in.Secrets[ClientSecretKey],
		RedirectURL:  redirectURI,
		Scopes:       o.Scopes,
		Endpoint: oauth2.Endpoint{
			AuthURL:   o.AuthURL,
			TokenURL:  o.TokenURL,
			AuthStyle: o.AuthStyle,
		},
	}
}

// Begin returns the provider's authorization URL. With PKCE the flow bytes hold
// the code verifier for Complete.
func (o OAuth2) Begin(_ context.Context, in credentials.BeginInput) (string, []byte, error) {
	cfg := o.config(in.Client, in.RedirectURI)
	var opts []oauth2.AuthCodeOption
	for k, v := range o.AuthParams {
		opts = append(opts, oauth2.SetAuthURLParam(k, v))
	}
	var flow []byte
	if o.PKCE {
		verifier := oauth2.GenerateVerifier()
		opts = append(opts, oauth2.S256ChallengeOption(verifier))
		var err error
		flow, err = cbor.Marshal(oauth2Flow{Verifier: verifier})
		if err != nil {
			return "", nil, err
		}
	}
	return cfg.AuthCodeURL(in.State, opts...), flow, nil
}

// Complete exchanges the callback's code for tokens. The state was already
// checked by the store, which found the flow by it.
func (o OAuth2) Complete(
	ctx context.Context,
	in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	if code := in.Callback.Get("error"); code != "" {
		if !credentials.ValidOAuth2ErrorCode(code) {
			code = "unrecognized"
		}
		return credentials.Credential{}, nil, &OAuth2Error{Code: code}
	}
	code := in.Callback.Get("code")
	if code == "" {
		return credentials.Credential{}, nil, errors.New("oauth2: callback has no code")
	}
	cfg := o.config(in.Client, in.RedirectURI)
	var opts []oauth2.AuthCodeOption
	if o.PKCE {
		var flow oauth2Flow
		if err := cbor.Unmarshal(in.Flow, &flow); err != nil || flow.Verifier == "" {
			return credentials.Credential{}, nil, errors.New("oauth2: flow has no PKCE verifier")
		}
		opts = append(opts, oauth2.VerifierOption(flow.Verifier))
	}
	tok, err := cfg.Exchange(withClient(ctx, in.HTTPClient), code, opts...)
	if err != nil {
		return credentials.Credential{}, nil, ScrubOAuth2Error(err)
	}
	cred, err := OAuth2Credential(tok, "")
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	var params credentials.Params
	if o.TokenParams != nil {
		params = o.TokenParams(tok)
	}
	return cred, params, nil
}

// Refresh gets a new access token. It keeps the old refresh token when the
// response omits one, and wraps credentials.ErrReauthRequired on invalid_grant.
func (o OAuth2) Refresh(
	ctx context.Context,
	client *http.Client,
	src credentials.Source,
) (credentials.Credential, error) {
	old, err := DecodeOAuth2Token(src.Credential)
	if err != nil {
		return credentials.Credential{}, err
	}
	if old.RefreshToken == "" {
		return credentials.Credential{}, fmt.Errorf(
			"oauth2: no refresh token: %w", credentials.ErrReauthRequired)
	}
	cfg := o.config(src.Client, "")
	// An expired access token makes the token source refresh.
	ts := cfg.TokenSource(withClient(ctx, client), &oauth2.Token{
		RefreshToken: old.RefreshToken,
		Expiry:       time.Now().Add(-time.Hour),
	})
	tok, err := ts.Token()
	if err != nil {
		err = ScrubOAuth2Error(err)
		var oe *OAuth2Error
		if errors.As(err, &oe) && oe.Code == "invalid_grant" {
			return credentials.Credential{}, fmt.Errorf(
				"%w: %w",
				credentials.ErrReauthRequired,
				err,
			)
		}
		return credentials.Credential{}, err
	}
	return OAuth2Credential(tok, old.RefreshToken)
}

// AccessToken returns the current access token, its type and expiry.
func (o OAuth2) AccessToken(
	_ context.Context,
	src credentials.Source,
) (string, string, time.Time, error) {
	t, err := DecodeOAuth2Token(src.Credential)
	if err != nil {
		return "", "", time.Time{}, err
	}
	return t.AccessToken, tokenType(t), src.Credential.ExpiresAt, nil
}

// Authorize sets "Authorization: <TokenType> <AccessToken>".
func (o OAuth2) Authorize(req *http.Request, src credentials.Source) error {
	t, err := DecodeOAuth2Token(src.Credential)
	if err != nil {
		return err
	}
	if t.AccessToken == "" {
		return errors.New("oauth2: credential has no access token")
	}
	req.Header.Set("Authorization", tokenType(t)+" "+t.AccessToken)
	return nil
}

func tokenType(t OAuth2Token) string {
	if t.TokenType == "" {
		return "Bearer"
	}
	return t.TokenType
}

// DecodeOAuth2Token decodes a credential whose Data is an OAuth2Token.
func DecodeOAuth2Token(c credentials.Credential) (OAuth2Token, error) {
	var t OAuth2Token
	if err := cbor.Unmarshal(c.Data, &t); err != nil {
		return OAuth2Token{}, errors.New("oauth2: credential data is not an OAuth2Token")
	}
	return t, nil
}

// OAuth2Credential is the credential for tok, keeping oldRefresh when tok has
// no refresh token.
func OAuth2Credential(tok *oauth2.Token, oldRefresh string) (credentials.Credential, error) {
	rt := tok.RefreshToken
	if rt == "" {
		rt = oldRefresh
	}
	data, err := cbor.Marshal(OAuth2Token{
		AccessToken:  tok.AccessToken,
		TokenType:    tok.Type(),
		RefreshToken: rt,
	})
	if err != nil {
		return credentials.Credential{}, err
	}
	return credentials.Credential{Data: data, ExpiresAt: tok.Expiry}, nil
}

func withClient(ctx context.Context, c *http.Client) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, oauth2.HTTPClient, c)
}

// ScrubOAuth2Error replaces an error from the oauth2 package, whose text can include the
// response body, with one carrying only the error code. A cancelled context
// stays detectable.
func ScrubOAuth2Error(err error) error {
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
		return &OAuth2Error{Code: code, StatusCode: status}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("oauth2: token request failed: %w", context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("oauth2: token request failed: %w", context.DeadlineExceeded)
	}
	return &OAuth2Error{}
}
