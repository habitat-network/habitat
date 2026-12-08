import posthog from "posthog-js";

// PostHog is reached through this app's own origin (src/server/posthogProxy.ts)
// rather than *.posthog.com, so tracker blockers that block PostHog's domains
// don't drop events. The path avoids words blockers match on ("posthog",
// "analytics", "tracking", "ingest").
export const POSTHOG_PROXY_PATH = "/relay-7f3a";

// PostHogConfig is what the browser needs to start PostHog, read from the
// Worker's POSTHOG_KEY and POSTHOG_HOST vars (src/server/fns/posthog.ts).
export interface PostHogConfig {
  key: string;
  // PostHog's app for the project's region (us.posthog.com or
  // eu.posthog.com), for links the SDK builds, like the toolbar's.
  uiHost: string;
}

let identity: { did: string; handle: string | null } | undefined;

// initPostHog starts PostHog in the browser, once. Everything PostHog can
// capture on its own is on; session replay, heatmaps and exception capture
// also need turning on in the project's settings in PostHog.
export function initPostHog(config: PostHogConfig) {
  if (typeof window === "undefined" || posthog.__loaded) return;
  posthog.init(config.key, {
    api_host: `${window.location.origin}${POSTHOG_PROXY_PATH}`,
    ui_host: config.uiHost,
    defaults: "2026-08-30",
    person_profiles: "identified_only",
    // Pageviews on every client-side navigation, and pageleaves.
    capture_pageview: "history_change",
    capture_pageleave: true,
    // Clicks, form changes and submits; rage and dead clicks.
    autocapture: true,
    rageclick: true,
    capture_dead_clicks: true,
    enable_heatmaps: true,
    // Web vitals and network timing.
    capture_performance: true,
    // Uncaught errors and unhandled rejections, for error tracking.
    capture_exceptions: true,
    // Session replay, with console logs.
    disable_session_recording: false,
    enable_recording_console_log: true,
    loaded: () => {
      if (identity) identifyMember(identity);
    },
  });
}

// identifyMember ties this browser's events to the member, by DID. The
// _member layout can learn who's signed in before PostHog has started; the
// identity is then applied once it has.
export function identifyMember(member: { did: string; handle: string | null }) {
  identity = member;
  if (posthog.__loaded) {
    posthog.identify(member.did, { handle: member.handle });
  }
}

// forgetMember unlinks this browser from the member on sign-out, so the next
// person to use it starts as a new anonymous visitor.
export function forgetMember() {
  identity = undefined;
  if (posthog.__loaded) posthog.reset();
}
