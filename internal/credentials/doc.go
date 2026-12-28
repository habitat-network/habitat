// Package credentials is the one store for third-party credentials in pear.
//
// See docs/superpowers/specs/2026-12-16-credential-store-design.md.
//
// Sources plug in as Go Provider values held in a Registry. A Provider only
// has to say which hosts it may talk to and how to authorize a request; the
// optional interfaces (RedirectConnector, FormConnector, Refresher,
// TokenExporter, WebhookVerifier, TLSConfigurer, ConnectHook, Disconnecter)
// are detected by the Store and add connect flows, refresh, token export and
// webhook verification.
//
// A Store, backed by pear's database, owns persistence, encryption, the
// refresh lease and audit. Consumers never see a credential: they get an
// http.RoundTripper, a short-lived token, or a yes/no on a webhook signature.
// No Store method returns a refresh token, client secret, API key or webhook
// secret.
//
// Like pear's other stores, a Store doesn't decide who may do what. Whoever
// uses a connection first checks that they may, and names whose it is.
package credentials
