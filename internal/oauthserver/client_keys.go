package oauthserver

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"

	josejson "github.com/go-jose/go-jose/v3/json"
	"github.com/hashicorp/go-retryablehttp"
	"github.com/ory/fosite"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/signedtoken"
)

// newKeyFetcher is what fosite and signingKey get the keys at a client's
// jwks_uri from. It fetches them with c, and leaves out those that isAffordable
// refuses.
func newKeyFetcher(c *http.Client) fosite.JWKSFetcherStrategy {
	documents := httpx.NewDocumentClient(c)
	documents.Transport = keySetTransport{documents.Transport}

	rc := retryablehttp.NewClient()
	rc.HTTPClient = documents
	rc.RetryMax = 1
	rc.Logger = nil
	return fosite.NewDefaultJWKSFetcherStrategy(fosite.JWKSFetcherWithHTTPClient(rc))
}

// keySetTransport leaves the keys that aren't affordable out of the key sets it
// fetches. That is done here, not with the set fosite's fetcher returns, since
// only decoding some keys is too much, and that set is shared between requests.
type keySetTransport struct {
	next http.RoundTripper
}

func (t keySetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	document := resp.Body // not the one it is replaced with
	defer func() { _ = document.Close() }()
	set, err := affordableKeys(document)
	resp.Body = io.NopCloser(bytes.NewReader(set))
	if err != nil {
		// It is for whoever reads the body. Returned from here, it would make the
		// fetcher ask again, and hide a status that says more.
		body, w := io.Pipe()
		_ = w.CloseWithError(err)
		resp.Body = body
	}
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	return resp, nil
}

// affordableKeys is the key set in document without the keys that aren't
// affordable.
func affordableKeys(document io.Reader) ([]byte, error) {
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(document).Decode(&set); err != nil {
		return nil, err
	}
	set.Keys = slices.DeleteFunc(set.Keys, func(key json.RawMessage) bool {
		return !isAffordable(key)
	})
	return json.Marshal(set)
}

// maxRSABits is the size of the largest RSA key that signatures are checked
// with. Anyone can publish a client, and a check takes about four times as long
// with a key of twice the size: a millisecond with this one, and most of a
// minute with one of 130 KB.
const maxRSABits = 8192

// isAffordable reports whether key can be decoded and used at little cost. A
// private key can't, since go-jose checks an RSA one while it decodes it, which
// takes seconds for one of 10 KB. fosite never accepted private keys anyway.
func isAffordable(key json.RawMessage) bool {
	var jwk struct {
		Type    string  `json:"kty"`
		Modulus string  `json:"n"`
		Private *string `json:"d"`
	}
	// go-jose's own decoder, or the two could read a key differently.
	if josejson.Unmarshal(key, &jwk) != nil || jwk.Private != nil {
		return false
	}
	if jwk.Type != "RSA" {
		return true
	}
	n, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(jwk.Modulus, "="))
	return err == nil && new(big.Int).SetBytes(n).BitLen() <= maxRSABits
}

// checkToken refuses, with refusal, a token that isn't one to parse (see
// signedtoken.Check). Every token from a client must pass this before fosite
// sees it.
func checkToken(token string, refusal *fosite.RFC6749Error) error {
	if token == "" {
		return nil // fosite says what is missing
	}
	if err := signedtoken.Check(token); err != nil {
		return refusal.WithWrap(err).WithDebug(err.Error()).WithHintf(
			"A token must be a compact JWT of at most %d characters without a key in its header.",
			signedtoken.MaxLength,
		)
	}
	return nil
}
