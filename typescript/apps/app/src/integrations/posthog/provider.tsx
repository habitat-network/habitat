import posthog from "posthog-js";
import { PostHogProvider as BasePostHogProvider } from "@posthog/react";
import type { ReactNode } from "react";
import { POSTHOG_UI_HOST, posthogApiHost } from "@/lib/posthog";

// PostHog runs only when VITE_POSTHOG_KEY is set at build time. Events go
// through the app's own origin (src/relay/worker.ts) so tracker
// blockers don't drop them. Everything PostHog can capture on its own is on;
// session replay, heatmaps and surveys also need turning on in the project's
// settings in PostHog.
if (typeof window !== "undefined" && import.meta.env.VITE_POSTHOG_KEY) {
  posthog.init(import.meta.env.VITE_POSTHOG_KEY, {
    api_host: posthogApiHost(),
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
  });
}

interface PostHogProviderProps {
  children: ReactNode;
}

export default function PostHogProvider({ children }: PostHogProviderProps) {
  return <BasePostHogProvider client={posthog}>{children}</BasePostHogProvider>;
}
