import posthog from "posthog-js";
import { PostHogProvider as BasePostHogProvider } from "@posthog/react";
import type { ReactNode } from "react";
import { initPostHog, type PostHogConfig } from "@/lib/posthog";

interface PostHogProviderProps {
  // From the root route's loader (getPostHogConfig); null leaves PostHog off.
  config: PostHogConfig | null;
  children: ReactNode;
}

export default function PostHogProvider({
  config,
  children,
}: PostHogProviderProps) {
  // Starts PostHog during the first render in the browser (a no-op on the
  // server and after the first time), so it's capturing before any effect.
  if (config) initPostHog(config);
  return <BasePostHogProvider client={posthog}>{children}</BasePostHogProvider>;
}
