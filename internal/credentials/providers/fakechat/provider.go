// Package fakechat is a test-only provider for the fake chat source the
// connector SDK is tested against (typescript/connectors/fake-source): an API
// key sent as a bearer token, and webhooks signed with HMAC-SHA256 under a
// per-connection secret in X-Fake-Signature as "sha256=<hex>". Pear registers
// it only when asked to (--credential_test_providers).
package fakechat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/habitat-network/habitat/internal/credentials"
)

// ID is the provider ID.
const ID credentials.ProviderID = "fakechat.test"

// Form fields.
const (
	fieldHost          = "host"
	fieldAPIKey        = "apiKey"
	fieldWebhookSecret = "webhookSecret"
)

// signatureHeader carries a webhook's signature, after signaturePrefix.
const (
	signatureHeader = "X-Fake-Signature"
	signaturePrefix = "sha256="
)

// secret is what Credential.Data holds.
type secret struct {
	APIKey        string `json:"apiKey"`
	WebhookSecret string `json:"webhookSecret"`
}

type provider struct{}

// New returns the fakechat provider.
func New() credentials.Provider {
	return credentials.Provider{
		ID:   ID,
		Name: "Fake chat",
		// Shareable, so the connector SDK's tests can use a member's
		// connection shared with the org's connectors.
		Shareable:  true,
		Hosts:      hosts,
		Authorizer: provider{},
		Form:       provider{},
		Verifier:   provider{},
	}
}

// Fields are the source's host, its API key and its webhook signing secret.
func (provider) Fields() []credentials.Field {
	return []credentials.Field{
		{Name: fieldHost, Label: "Source host (e.g. chat.example.com)"},
		{Name: fieldAPIKey, Label: "API key", Secret: true},
		{Name: fieldWebhookSecret, Label: "Webhook signing secret", Secret: true},
	}
}

// Submit keeps the key and the signing secret, and the host as a param.
func (provider) Submit(
	_ context.Context,
	values map[string]string,
	_ credentials.Client,
) (credentials.Credential, credentials.Params, error) {
	host := values[fieldHost]
	if err := validateHost(host); err != nil {
		return credentials.Credential{}, nil, err
	}
	s := secret{APIKey: values[fieldAPIKey], WebhookSecret: values[fieldWebhookSecret]}
	if s.APIKey == "" {
		return credentials.Credential{}, nil, errors.New("api key is required")
	}
	data, err := json.Marshal(s)
	if err != nil {
		return credentials.Credential{}, nil, fmt.Errorf("fakechat: %w", err)
	}
	return credentials.Credential{Data: data}, credentials.Params{fieldHost: host}, nil
}

// hosts is the connection's one host.
func hosts(params credentials.Params) ([]credentials.HostRule, error) {
	host := params[fieldHost]
	if err := validateHost(host); err != nil {
		return nil, err
	}
	return []credentials.HostRule{credentials.HostRule(host)}, nil
}

// Authorize sends the API key as a bearer token.
func (provider) Authorize(req *http.Request, src credentials.Source) error {
	s, err := decode(src.Credential)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.APIKey)
	return nil
}

// VerifyWebhook checks X-Fake-Signature against the connection's secret.
func (provider) VerifyWebhook(src credentials.Source, body []byte, headers http.Header) error {
	s, err := decode(src.Credential)
	if err != nil || s.WebhookSecret == "" {
		return credentials.ErrInvalidSignature
	}
	got, ok := strings.CutPrefix(headers.Get(signatureHeader), signaturePrefix)
	if !ok {
		return credentials.ErrInvalidSignature
	}
	sig, err := hex.DecodeString(got)
	if err != nil {
		return credentials.ErrInvalidSignature
	}
	mac := hmac.New(sha256.New, []byte(s.WebhookSecret))
	mac.Write(body)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return credentials.ErrInvalidSignature
	}
	return nil
}

func decode(c credentials.Credential) (secret, error) {
	var s secret
	if err := json.Unmarshal(c.Data, &s); err != nil {
		return secret{}, fmt.Errorf("fakechat: stored credential: %w", err)
	}
	return s, nil
}

// validateHost accepts a bare hostname: no scheme, path, port or wildcard.
func validateHost(host string) error {
	if host == "" {
		return errors.New("host is required")
	}
	if strings.ContainsAny(host, "/:*@ ") {
		return errors.New("host must be a bare hostname")
	}
	return nil
}
