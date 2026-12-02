# Sap — Permissioned spaces sync utility 

Sap implements the sync protocol from the [permissioned data proposal](https://github.com/bluesky-social/proposals/blob/main/0016-permissioned-data/README.md).
It can be used by your app to crawl the permissioned spaces a user has access to, pull all the records from those spaces' repos, and receive notifications to keep the repos up-to-date.
Your app can poll Sap for new messages which are stored in a durable outbox until acknowledged.

## Quick start

To create a new instance of Sap and start the sync engine loop:

```go
import (
    "github.com/habitat-network/habitat/pkg/sap"
    "go.opentelemetry.io/otel"
    "github.com/bluesky-social/indigo/atproto/identity/apidir"
)

sap.New(sap.Config{
    DB:          db,
    OAuthClient: oauthApp, // indigo's *oauth.ClientApp
    Directory:   apidir.NewAPIDirectory("https://pear.habitat.network"), // to use Habitat's Space proxy
    Endpoint:     "https://your.app.com", // registered with space hosts to receive space notification XRPC calls
    NotifySecret: notifySecret,           // keys the per-space tokens hosts send back with each notification
    Meter:       otel.Meter("sap"),
    Tracer:      otel.Tracer("sap"),
})

go func() {
  // Runs the sync engine and crawl resumption/recrawl loop until ctx is
  // cancelled.
  if err := s.Start(ctx); err != nil {
      log.Fatal(err)
  }
}()
```

Once a user auth flow is complete (usually the OAuth callback handler), you provide the ClientSession.SessionID to sap so it can crawl the user's spaces, start syncing and register for notifications. 

```go
if err := s.AddSession(ctx, did, sessionID); err != nil {
    log.Fatal(err)
}

```

Space hosts register sap for notifications when it calls `com.atproto.space.authorizeSpaceSync`, and then call
`com.atproto.space.confirmRegistration` and `com.atproto.space.notifySpaceUpdate` on `Endpoint`. Mount sap's
handlers for them on the mux that serves `Endpoint`:

```go
s.HandleNotifications(mux)
```

## Consuming the outbox

Once sessions have been added to Sap, the outbox will get populated with record updates from various repos the user has access to.

```go
for {
    msgs, err := s.Outbox().Poll(ctx, 100 /* limit */)
    if err != nil {
        log.Fatal(err)
    }
    for _, msg := range msgs {
        // msg.URI is the space record URI (`at://<space host>/space/<space type>/<space key>/<repo>/<collection>/<record key>`)
        // msg.Value is the record's JSON value
        if err := s.Outbox().Ack(ctx, msg.ID); err != nil {
            log.Fatal(err)
        }
    }
    if len(msgs) == 0 {
        <-s.Outbox().Watch() // will ping when new messages are available in the outbox
    }
}
```

## Configuration

| Field | Description |
|---|---|
| `DB` | GORM database handle (schema migrated automatically on initialization) |
| `OAuthClient` | `*oauth.ClientApp` whose `Store` `AddSession` resumes sessions from |
| `Directory` | AT Protocol DID directory for commit-signature verification; nil verifies by hash only |
| `Endpoint` | sap's public base URL registered with hosts for notifications; empty disables registration |
| `NotifySecret` | Key for the per-space notification tokens; required when `Endpoint` is set |
| `Parallelism` | Sync worker pool size (default 5) |
| `CrawlInterval` | How often every session is re-crawled (default 1h) |
| `Meter` / `Tracer` | OpenTelemetry instrumentation (nil = no-op) |

Metrics are prefixed `sap.crawler.*` and `sap.syncer.*`; see each package's
`New`/telemetry setup for exact names.
