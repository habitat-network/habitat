import posthog from "posthog-js";
import { PostHogProvider as BasePostHogProvider } from "@posthog/react";
import type { ReactNode } from "react";
import { initPostHog } from "@/lib/posthog";

interface PostHogProviderProps {
  children: ReactNode;
}

export default function PostHogProvider({ children }: PostHogProviderProps) {
  // Starts PostHog during the first render in the browser (a no-op on the
  // server and after the first time), so it's capturing before any effect.
  initPostHog();
  return <BasePostHogProvider client={posthog}>{children}</BasePostHogProvider>;
}
