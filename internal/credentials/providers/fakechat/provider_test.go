package fakechat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
)

func connect(t *testing.T) credentials.Source {
	t.Helper()
	cred, params, err := provider{}.Submit(context.Background(), map[string]string{
		"host": "chat.example.com", "apiKey": "k1", "webhookSecret": "s3cret",
	}, credentials.Client{})
	require.NoError(t, err)
	return credentials.Source{Credential: cred, Params: params}
}

func TestFakechatRegisters(t *testing.T) {
	_, err := credentials.NewRegistry(New())
	require.NoError(t, err)
}

func TestSubmitAndAuthorize(t *testing.T) {
	src := connect(t)
	hosts, err := hosts(src.Params)
	require.NoError(t, err)
	require.Equal(t, []credentials.HostRule{"chat.example.com"}, hosts)

	req, err := http.NewRequest(http.MethodGet, "https://chat.example.com/api/users", http.NoBody)
	require.NoError(t, err)
	require.NoError(t, provider{}.Authorize(req, src))
	require.Equal(t, "Bearer k1", req.Header.Get("Authorization"))
}

func TestSubmitRefusesBadInput(t *testing.T) {
	for _, values := range []map[string]string{
		{"host": "", "apiKey": "k"},
		{"host": "https://chat.example.com", "apiKey": "k"},
		{"host": "chat.example.com:8443", "apiKey": "k"},
		{"host": "chat.example.com"},
	} {
		_, _, err := provider{}.Submit(context.Background(), values, credentials.Client{})
		require.Error(t, err, values)
	}
}

func TestVerifyWebhook(t *testing.T) {
	src := connect(t)
	body := []byte(`{"type":"message.created"}`)
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write(body)
	good := http.Header{"X-Fake-Signature": {"sha256=" + hex.EncodeToString(mac.Sum(nil))}}
	require.NoError(t, provider{}.VerifyWebhook(src, body, good))

	for name, headers := range map[string]http.Header{
		"no header":    {},
		"no prefix":    {"X-Fake-Signature": {hex.EncodeToString(mac.Sum(nil))}},
		"wrong secret": {"X-Fake-Signature": {"sha256=" + hex.EncodeToString(sha256.New().Sum(nil))}},
		"not hex":      {"X-Fake-Signature": {"sha256=zz"}},
	} {
		err := provider{}.VerifyWebhook(src, body, headers)
		require.True(t, errors.Is(err, credentials.ErrInvalidSignature), name)
	}
	require.ErrorIs(
		t,
		provider{}.VerifyWebhook(src, []byte("tampered"), good),
		credentials.ErrInvalidSignature,
	)
}
