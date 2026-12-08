// PostHog's settings, shared by the browser SDK
// (src/integrations/posthog/provider.tsx) and the Worker's proxy
// (src/server/posthogProxy.ts). Kept apart from posthog-js so the Worker
// doesn't bundle the SDK.

// PostHog is reached through this app's own origin rather than
// *.posthog.com, so tracker blockers that block PostHog's domains don't drop
// events. The path avoids words blockers match on ("posthog", "analytics",
// "tracking", "ingest").
export const POSTHOG_PROXY_PATH = "/relay-7f3a";

// POSTHOG_API_HOST is PostHog's ingestion host for the project's region:
// us.i.posthog.com (the default) or eu.i.posthog.com, from VITE_POSTHOG_HOST.
// Vite inlines it into both the browser and the Worker build.
export const POSTHOG_API_HOST = new URL(
  import.meta.env.VITE_POSTHOG_HOST || "https://us.i.posthog.com",
).host;

// POSTHOG_UI_HOST is PostHog's app, for links the SDK builds (the toolbar).
export const POSTHOG_UI_HOST = `https://${POSTHOG_API_HOST.replace(".i.posthog.com", ".posthog.com")}`;
