package llmgateway

import "net/http"

// placeholderAPIKey is the key given to providers whose client library
// requires one. It is never sent: [stripAuth] removes whatever the library
// sets, and the credential store adds the connection's real key.
const placeholderAPIKey = "credential-store"

// stripAuth returns a RoundTripper that removes the credentials langchaingo
// puts on a request itself (its own headers, and the key query parameter
// googleai authenticates with) before calling next, so the only credential
// upstream is the one the credential store applies. next must be the store's
// transport, which overwrites its own header.
func stripAuth(next http.RoundTripper) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Del("Authorization")
		req.Header.Del("X-Api-Key")
		req.Header.Del("X-Goog-Api-Key")
		q := req.URL.Query()
		if q.Has("key") {
			q.Del("key")
			req.URL.RawQuery = q.Encode()
		}
		return next.RoundTrip(req)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
