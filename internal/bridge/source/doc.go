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
// Pages and windows in a content pass (a full crawl, an incremental crawl, a
// prune; see bridge.FullCrawler for the contract): every content pass runs in
// slices. The host treats a connector that returns nil as having FINISHED the
// pass: after a full crawl it sweeps everything the crawl did not see, after
// an incremental crawl or a prune it stamps the pass done. The only way to
// end a pass early with nil is to have been told to by the kit's SliceDone
// (it returned true): the host then runs the next slice, which resumes from
// the saved checkpoint. Every other early end (a page cap, a slice cap, a
// loop, a failed fetch) must be returned as an error, never swallowed into
// nil. Save a checkpoint after each page or window slice so a resume loses
// nothing: in bridge.FullCrawlPass for a full crawl, bridge.PrunePass for a
// prune, a pass of the connector's own for an incremental crawl. SliceDone
// turns true early when access work of the connection waits, but only once
// the run has saved a checkpoint, so each slice keeps its progress.
//
// Nothing here logs request headers, tokens or bodies.
package source
