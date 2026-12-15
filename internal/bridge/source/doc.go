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
// Pages and windows in a full crawl: the host treats a connector that returns
// nil from a full crawl as having FINISHED the crawl, and sweeps everything it
// did not see. The only way to end a crawl early with nil is to have been told
// to by the kit's SliceDone (it returned true): the host then resumes from the
// saved checkpoint. Every other early end (a page cap, a slice cap, a loop, a
// failed fetch) must be returned as an error, never swallowed into nil. Save
// a checkpoint (bridge.FullCrawlPass) after each page or window slice so a
// resume loses nothing.
//
// Nothing here logs request headers, tokens or bodies.
package source
