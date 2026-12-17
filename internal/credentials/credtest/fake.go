// Package credtest provides a scriptable credentials.Provider for tests.
package credtest

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/habitat-network/habitat/internal/credentials"
)

// FakeProvider implements Provider and every optional interface.
type FakeProvider struct {
	PID credentials.ProviderID
	// Host is the single host Hosts allows.
	Host string
	// RefreshFunc scripts Refresh; nil returns the source credential unchanged.
	RefreshFunc  func(credentials.Source) (credentials.Credential, error)
	RefreshCalls atomic.Int64
	// Exports makes AccessToken succeed; otherwise it returns ErrNotExportable.
	Exports bool
	// WebhookSecretOK makes VerifyWebhook accept; otherwise ErrInvalidSignature.
	WebhookSecretOK bool
	// AuthorizeFunc scripts Authorize; nil sets a bearer token.
	AuthorizeFunc func(*http.Request, credentials.Source) error
	// TLSConfigFunc scripts TLSConfig; nil returns no config.
	TLSConfigFunc func(credentials.Source) (*tls.Config, error)
}

func NewFake(id credentials.ProviderID, host string) *FakeProvider {
	return &FakeProvider{PID: id, Host: host}
}

// ErrNotExportable is returned by AccessToken when Exports is false.
var ErrNotExportable = errNotExportable{}

type errNotExportable struct{}

func (errNotExportable) Error() string { return "credtest: token export disabled" }

// ID returns PID.
func (f *FakeProvider) ID() credentials.ProviderID { return f.PID }

// Hosts returns the single rule Host.
func (f *FakeProvider) Hosts(
	credentials.Params,
	credentials.Params,
) ([]credentials.HostRule, error) {
	return []credentials.HostRule{credentials.HostRule(f.Host)}, nil
}

// Authorize runs AuthorizeFunc, or sets "Authorization: Bearer <Credential.Data>".
func (f *FakeProvider) Authorize(req *http.Request, src credentials.Source) error {
	if f.AuthorizeFunc != nil {
		return f.AuthorizeFunc(req, src)
	}
	req.Header.Set("Authorization", "Bearer "+string(src.Credential.Data))
	return nil
}

// Begin returns "https://<Host>/authorize?state=<State>" and the state as the flow.
func (f *FakeProvider) Begin(_ context.Context, in credentials.BeginInput) (string, []byte, error) {
	u := url.URL{
		Scheme:   "https",
		Host:     f.Host,
		Path:     "/authorize",
		RawQuery: url.Values{"state": {in.State}}.Encode(),
	}
	return u.String(), []byte(in.State), nil
}

// Complete returns a credential whose Data is the callback "code" value.
func (f *FakeProvider) Complete(
	_ context.Context,
	in credentials.CompleteInput,
) (credentials.Credential, credentials.Params, error) {
	return credentials.Credential{Data: []byte(in.Callback.Get("code"))}, in.Params, nil
}

// Fields declares one secret field, "token".
func (f *FakeProvider) Fields() []credentials.Field {
	return []credentials.Field{{Name: "token", Label: "Token", Secret: true}}
}

// Submit returns a credential whose Data is values["token"].
func (f *FakeProvider) Submit(
	_ context.Context,
	values map[string]string,
	_ credentials.IntegrationConfig,
) (credentials.Credential, credentials.Params, error) {
	return credentials.Credential{Data: []byte(values["token"])}, nil, nil
}

// TLSConfig runs TLSConfigFunc, or returns no config.
func (f *FakeProvider) TLSConfig(src credentials.Source) (*tls.Config, error) {
	if f.TLSConfigFunc != nil {
		return f.TLSConfigFunc(src)
	}
	return nil, nil
}

// Refresh counts the call, then runs RefreshFunc or returns the credential unchanged.
func (f *FakeProvider) Refresh(
	_ context.Context,
	_ *http.Client,
	src credentials.Source,
) (credentials.Credential, error) {
	f.RefreshCalls.Add(1)
	if f.RefreshFunc != nil {
		return f.RefreshFunc(src)
	}
	return src.Credential, nil
}

// AccessToken returns string(Credential.Data), "Bearer" and Credential.ExpiresAt when Exports is true.
func (f *FakeProvider) AccessToken(
	_ context.Context,
	src credentials.Source,
) (string, string, time.Time, error) {
	if !f.Exports {
		return "", "", time.Time{}, ErrNotExportable
	}
	return string(src.Credential.Data), "Bearer", src.Credential.ExpiresAt, nil
}

// VerifyWebhook returns nil when WebhookSecretOK, else ErrInvalidSignature.
func (f *FakeProvider) VerifyWebhook(credentials.Source, []byte, http.Header) error {
	if f.WebhookSecretOK {
		return nil
	}
	return credentials.ErrInvalidSignature
}

// AfterConnect returns params unchanged.
func (f *FakeProvider) AfterConnect(
	_ context.Context,
	_ *http.Client,
	params credentials.Params,
) (credentials.Params, error) {
	return params, nil
}

// BeforeDelete does nothing.
func (f *FakeProvider) BeforeDelete(context.Context, *http.Client, credentials.Source) error {
	return nil
}

var (
	_ credentials.Provider          = (*FakeProvider)(nil)
	_ credentials.RedirectConnector = (*FakeProvider)(nil)
	_ credentials.FormConnector     = (*FakeProvider)(nil)
	_ credentials.TLSConfigurer     = (*FakeProvider)(nil)
	_ credentials.Refresher         = (*FakeProvider)(nil)
	_ credentials.TokenExporter     = (*FakeProvider)(nil)
	_ credentials.WebhookVerifier   = (*FakeProvider)(nil)
	_ credentials.ConnectHook       = (*FakeProvider)(nil)
	_ credentials.Disconnecter      = (*FakeProvider)(nil)
)
