// Package source holds small helpers a connector uses to call a source's HTTP
// API safely: a response classifier, a backoff chain and a requester that
// ties them to a request budget.
//
// The package depends on nothing in internal/bridge. A connector maps the
// requester's verdicts onto the host's error types through an [ErrorMapper]
// (bridge.SourceErrors in internal/bridge): a transient failure or rate limit
// becomes a *bridge.SnoozeError, which the host turns into a River snooze,
// and a rejected credential becomes a *bridge.CredentialsError.
//
// Nothing here logs request headers, tokens or bodies.
package source
