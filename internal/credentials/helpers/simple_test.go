package helpers_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/fxamacker/cbor/v2"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/stretchr/testify/require"
)

func newReq() *http.Request {
	r, _ := http.NewRequest(http.MethodGet, "https://api.example.com", http.NoBody)
	return r
}

func TestAPIKeyAuthorizeDefaultsAndOverrides(t *testing.T) {
	a := helpers.APIKey{}
	require.Len(t, a.Fields(), 1)
	require.Equal(t, "apiKey", a.Fields()[0].Name)
	require.True(t, a.Fields()[0].Secret)

	cred, params, err := a.Submit(
		context.Background(),
		map[string]string{"apiKey": "k1"},
		credentials.IntegrationConfig{},
	)
	require.NoError(t, err)
	require.Nil(t, params)
	src := credentials.Source{Credential: cred}

	r := newReq()
	require.NoError(t, a.Authorize(r, src))
	require.Equal(t, "Bearer k1", r.Header.Get("Authorization"))

	// struct override
	r = newReq()
	require.NoError(t, helpers.APIKey{Header: "X-Key", Format: "%s"}.Authorize(r, src))
	require.Equal(t, "k1", r.Header.Get("X-Key"))

	// config override beats struct
	src.Integration.Config = credentials.Params{"header": "X-Api", "format": "Token %s"}
	r = newReq()
	require.NoError(t, helpers.APIKey{Header: "X-Key", Format: "%s"}.Authorize(r, src))
	require.Equal(t, "Token k1", r.Header.Get("X-Api"))
	require.Empty(t, r.Header.Get("X-Key"))

	_, _, err = a.Submit(
		context.Background(),
		map[string]string{"apiKey": ""},
		credentials.IntegrationConfig{},
	)
	require.Error(t, err)
}

func TestAPIKeyRejectsInjection(t *testing.T) {
	cred := credentials.Credential{Data: []byte("k")}
	for name, cfg := range map[string]credentials.Params{
		"newline header": {"header": "X-A\r\nEvil: 1"},
		"space header":   {"header": "X A"},
		"no verb":        {"format": "Bearer"},
		"two verbs":      {"format": "%s %s"},
		"other verb":     {"format": "%d %s"},
	} {
		t.Run(name, func(t *testing.T) {
			err := helpers.APIKey{}.Authorize(newReq(), credentials.Source{
				Credential: cred, Integration: credentials.IntegrationConfig{Config: cfg},
			})
			require.Error(t, err)
		})
	}
}

func TestBasicAuthorize(t *testing.T) {
	b := helpers.Basic{}
	require.Len(t, b.Fields(), 2)
	cred, _, err := b.Submit(
		context.Background(),
		map[string]string{"username": "u", "password": "p:w"},
		credentials.IntegrationConfig{},
	)
	require.NoError(t, err)
	r := newReq()
	require.NoError(t, b.Authorize(r, credentials.Source{Credential: cred}))
	u, p, ok := r.BasicAuth()
	require.True(t, ok)
	require.Equal(t, "u", u)
	require.Equal(t, "p:w", p)

	_, _, err = b.Submit(
		context.Background(),
		map[string]string{"username": "", "password": "x"},
		credentials.IntegrationConfig{},
	)
	require.Error(t, err)
}

func sign(secret, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func TestHMACWebhook(t *testing.T) {
	h := helpers.HMACWebhook{Header: "X-Sig", Prefix: "sha256=", SecretField: "signing_secret"}
	mk := func(secret string) credentials.Source {
		b, err := cbor.Marshal(map[string]string{"signing_secret": secret})
		require.NoError(t, err)
		return credentials.Source{Integration: credentials.IntegrationConfig{Secret: b}}
	}
	body := []byte(`{"a":1}`)
	hdr := func(v string) http.Header { return http.Header{"X-Sig": {v}} }

	require.NoError(t, h.VerifyWebhook(mk("s3"), body, hdr(sign("s3", string(body)))))
	require.ErrorIs(
		t,
		h.VerifyWebhook(mk("s3"), []byte(`{"a":2}`), hdr(sign("s3", string(body)))),
		credentials.ErrInvalidSignature,
	)
	require.ErrorIs(
		t,
		h.VerifyWebhook(mk("other"), body, hdr(sign("s3", string(body)))),
		credentials.ErrInvalidSignature,
	)
	// empty secret never verifies, even with a signature computed from ""
	require.ErrorIs(
		t,
		h.VerifyWebhook(mk(""), body, hdr(sign("", string(body)))),
		credentials.ErrInvalidSignature,
	)
	require.ErrorIs(
		t,
		h.VerifyWebhook(credentials.Source{}, body, hdr(sign("", string(body)))),
		credentials.ErrInvalidSignature,
	)
	// missing header, missing prefix, bad hex
	require.ErrorIs(
		t,
		h.VerifyWebhook(mk("s3"), body, http.Header{}),
		credentials.ErrInvalidSignature,
	)
	require.ErrorIs(
		t,
		h.VerifyWebhook(mk("s3"), body, hdr(sign("s3", string(body))[7:])),
		credentials.ErrInvalidSignature,
	)
	require.ErrorIs(
		t,
		h.VerifyWebhook(mk("s3"), body, hdr("sha256=zz")),
		credentials.ErrInvalidSignature,
	)
}
