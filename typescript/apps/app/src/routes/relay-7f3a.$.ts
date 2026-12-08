import { createFileRoute } from "@tanstack/react-router";
import { proxyPostHog } from "@/server/posthogProxy";

// /relay-7f3a/* is PostHog's reverse proxy (src/server/posthogProxy.ts): the
// browser SDK sends events and loads its bundles here, on the app's own
// origin, so tracker blockers don't drop them. The path must match
// POSTHOG_PROXY_PATH in src/lib/posthog.ts.
export const Route = createFileRoute("/relay-7f3a/$")({
  server: {
    handlers: {
      ANY: ({ request }) => proxyPostHog(request),
    },
  },
});
