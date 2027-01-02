import posthog from "posthog-js";
import { POSTHOG_PROXY_PATH, POSTHOG_UI_HOST } from "@/lib/posthogSettings";
import type { Member } from "@/server/fns/auth";

// PostHog runs only when VITE_POSTHOG_KEY is set at build time. Events go
// through this app's own origin (src/server/posthogProxy.ts) so tracker
// blockers don't drop them. Everything PostHog can capture on its own is on;
// session replay, heatmaps and exception capture also need turning on in the
// project's settings in PostHog.
const enabled =
  typeof window !== "undefined" && Boolean(import.meta.env.VITE_POSTHOG_KEY);

if (enabled) {
  posthog.init(import.meta.env.VITE_POSTHOG_KEY, {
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
    enable_recording_console_log: false,
    session_recording: {
      maskAllInputs: true,
      maskTextSelector: '*',
    },
    mask_all_text: true,
  });
}

// posthog-js logs a console error when it is called before init, so the app
// goes through the functions below, which do nothing when PostHog is off,
// rather than calling posthog-js itself.

// identifyMember ties this browser's PostHog events to the member, by DID.
// PostHog ignores repeat calls while the DID is unchanged.
export function identifyMember(member: Pick<Member, "did" | "handle">) {
  if (enabled) posthog.identify(member.did, { handle: member.handle });
}

// resetMember unties this browser from the member, on sign-out.
export function resetMember() {
  if (enabled) posthog.reset();
}

export { posthog };
