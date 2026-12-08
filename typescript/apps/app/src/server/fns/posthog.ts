import { createServerFn } from "@tanstack/react-start";
import { env } from "cloudflare:workers";
import type { PostHogConfig } from "@/lib/posthog";
import { posthogHosts } from "@/server/posthogProxy";

// getPostHogConfig gives the browser PostHog's project key, or null when the
// Worker's POSTHOG_KEY var is empty and PostHog stays off. The key is a
// public, write-only project key, so it can be sent to anyone.
export const getPostHogConfig = createServerFn({ method: "GET" }).handler(
  (): PostHogConfig | null =>
    env.POSTHOG_KEY
      ? { key: env.POSTHOG_KEY, uiHost: posthogHosts().ui }
      : null,
);
