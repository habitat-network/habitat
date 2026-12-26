package signedtoken

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/require"
)

func newSigner(t *testing.T, opts jose.SignerOptions) (jose.Signer, *ecdsa.PublicKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	signer, err := jose.NewSigner(jose.SigningKey{
		Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: key, KeyID: "key-1"},
	}, &opts)
	require.NoError(t, err)
	return signer, &key.PublicKey
}

func sign(t *testing.T, signer jose.Signer, claims map[string]any) string {
	t.Helper()
	token, err := jwt.Signed(signer).Claims(claims).Serialize()
	require.NoError(t, err)
	return token
}

func TestParse(t *testing.T) {
	signer, key := newSigner(t, *(&jose.SignerOptions{}).WithType("oauth+JWT"))
	short := sign(t, signer, map[string]any{"sub": "someone"})
	padding := func(n int) map[string]any {
		return map[string]any{"sub": "someone", "padding": strings.Repeat("x", n)}
	}
	// Three characters of a token carry two and a quarter bytes of padding.
	long := sign(t, signer, padding((MaxLength-1000)*3/4))
	require.Greater(t, len(long), MaxLength-1200)

	header, rest, _ := strings.Cut(short, ".")

	for name, token := range map[string]string{
		"short": short, "long": long,
		// fosite takes these too.
		"after a space": " " + short,
		"wrapped":       header[:8] + "\r\n\t" + header[8:] + "\n ." + rest + "\n",
		"padded":        header + "==." + rest,
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, Check(token))
			parsed, err := Parse(token)
			require.NoError(t, err)
			require.Equal(t, "oauth+JWT", parsed.Headers[0].ExtraHeaders["typ"])
			var claims jwt.Claims
			require.NoError(t, parsed.Claims(key, &claims))
			require.Equal(t, "someone", claims.Subject)
		})
	}
}

// Whoever checks the signature decides which of these it takes. Many accounts sign
// service auth with ES256K, which go-jose has no name for.
func TestParseReadsEveryAlgorithm(t *testing.T) {
	for _, alg := range []string{"ES256", "ES256K", "RS256", "PS512"} {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"` + alg + `"}`))
		parsed, err := Parse(header + ".e30.AAAA")
		require.NoError(t, err)
		require.Equal(t, alg, parsed.Headers[0].Algorithm)
	}
}

func TestRefused(t *testing.T) {
	signer, _ := newSigner(t, jose.SignerOptions{})
	parts := strings.Split(sign(t, signer, map[string]any{"sub": "someone"}), ".")
	withKey, _ := newSigner(t, jose.SignerOptions{EmbedJWK: true})
	full, err := json.Marshal(map[string]any{
		"protected": parts[0], "payload": parts[1], "signature": parts[2],
	})
	require.NoError(t, err)
	header := func(json string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(json)) + "." + parts[1] + "." + parts[2]
	}

	for name, token := range map[string]string{
		"a key in the header":   sign(t, withKey, map[string]any{"sub": "someone"}),
		"no key where one goes": header(`{"alg":"ES256","jwk":null}`),
		"a key named twice":     header(`{"alg":"ES256","jwk":null,"jwk":{}}`),
		"another name twice":    header(`{"private":1,"private":2}`),
		"too long": sign(t, signer, map[string]any{
			"padding": strings.Repeat("x", MaxLength*3/4),
		}),
		"JSON":                string(full),
		"JSON after a space":  " " + string(full),
		"empty":               "",
		"no token":            "not a token",
		"no header":           "." + parts[1] + "." + parts[2],
		"header is no object": header(`"ES256"`),
		"header is null":      header(`null`),
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, Check(token), ErrRefused)
			_, err := Parse(token)
			require.ErrorIs(t, err, ErrRefused)
			require.NotContains(t, err.Error(), parts[1])
			require.NotContains(t, err.Error(), "private")
		})
	}
	for _, alg := range []string{"none", "HS256", "EdDSA", ""} {
		t.Run("signed with "+alg, func(t *testing.T) {
			_, err := Parse(header(`{"alg":"` + alg + `"}`))
			require.Error(t, err)
		})
	}
	t.Run("a part missing", func(t *testing.T) {
		_, err := Parse(parts[0] + "." + parts[1])
		require.Error(t, err)
	})
}
