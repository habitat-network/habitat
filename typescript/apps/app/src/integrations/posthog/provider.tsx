import { PostHogProvider as BasePostHogProvider } from "@posthog/react";
import type { ReactNode } from "react";
import { posthog } from "./client";

interface PostHogProviderProps {
  children: ReactNode;
}

export default function PostHogProvider({ children }: PostHogProviderProps) {
  return <BasePostHogProvider client={posthog}>{children}</BasePostHogProvider>;
}
