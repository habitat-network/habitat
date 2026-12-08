// The path PostHog traffic takes on the app's own origin. The relay Worker
// (src/relay/worker.ts) is routed at app.habitat.network/relay-7f3a/* in
// terraform/cloudflare/main.tf, ahead of the app Worker. Keep the three in
// step. The name avoids words blockers match on ("posthog", "analytics",
// "tracking", "ingest").
export const POSTHOG_PROXY_PATH = "/relay-7f3a";
