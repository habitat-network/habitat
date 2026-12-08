// PostHog's settings, shared by the browser SDK (src/lib/posthog.ts) and the
// Worker's proxy (src/server/posthogProxy.ts). Kept apart from posthog-js so
// the Worker doesn't bundle the SDK.

// The PostHog project's key: public and write-only (it can only send
// events), so it lives in the code. Empty leaves PostHog off.
export const POSTHOG_KEY = "";

// PostHog is reached through this app's own origin rather than
// *.posthog.com, so tracker blockers that block PostHog's domains don't drop
// events. The path avoids words blockers match on ("posthog", "analytics",
// "tracking", "ingest").
export const POSTHOG_PROXY_PATH = "/relay-7f3a";

// PostHog's region: the proxy forwards to its ingestion host, and UI_HOST is
// its app, for links the SDK builds (the toolbar). Use eu.i.posthog.com and
// https://eu.posthog.com for an EU project.
export const POSTHOG_API_HOST = "us.i.posthog.com";
export const POSTHOG_UI_HOST = "https://us.posthog.com";
