import { POSTHOG_PROXY_PATH } from "@/relay/path";

// In production the SDK reaches PostHog through the app's own origin, at
// POSTHOG_PROXY_PATH, which the relay Worker (src/relay/worker.ts) forwards to
// PostHog, so tracker blockers don't drop events. Local dev has no relay, so
// it talks to PostHog directly.
const directHost =
  import.meta.env.VITE_POSTHOG_HOST || "https://us.i.posthog.com";

export function posthogApiHost(): string {
  return import.meta.env.DEV
    ? directHost
    : `${window.location.origin}${POSTHOG_PROXY_PATH}`;
}

// POSTHOG_UI_HOST is PostHog's app, for links the SDK builds (the toolbar).
export const POSTHOG_UI_HOST = `https://${new URL(directHost).host.replace(".i.posthog.com", ".posthog.com")}`;
