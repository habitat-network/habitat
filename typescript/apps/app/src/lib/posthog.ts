import posthog from "posthog-js";
import {
  POSTHOG_KEY,
  POSTHOG_PROXY_PATH,
  POSTHOG_UI_HOST,
} from "@/lib/posthogSettings";

let identity: { did: string; handle: string | null } | undefined;

// initPostHog starts PostHog in the browser, once. Everything PostHog can
// capture on its own is on; session replay, heatmaps and exception capture
// also need turning on in the project's settings in PostHog.
export function initPostHog() {
  if (typeof window === "undefined" || !POSTHOG_KEY || posthog.__loaded) {
    return;
  }
  posthog.init(POSTHOG_KEY, {
    api_host: `${window.location.origin}${POSTHOG_PROXY_PATH}`,
    ui_host: POSTHOG_UI_HOST,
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
