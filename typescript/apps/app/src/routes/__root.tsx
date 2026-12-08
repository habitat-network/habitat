import {
  HeadContent,
  Scripts,
  createRootRouteWithContext,
} from "@tanstack/react-router";
import type { QueryClient } from "@tanstack/react-query";
import { TanStackRouterDevtoolsPanel } from "@tanstack/react-router-devtools";
import { TanStackDevtools } from "@tanstack/react-devtools";
import { Toaster } from "internal/components/ui";

import TanStackQueryDevtools from "../integrations/tanstack-query/devtools";
import PostHogProvider from "../integrations/posthog/provider";
import appCss from "../styles.css?url";
import { getPostHogConfig } from "../server/fns/posthog";

interface MyRouterContext {
  queryClient: QueryClient;
}

export const Route = createRootRouteWithContext<MyRouterContext>()({
  head: () => ({
    meta: [
      { charSet: "utf-8" },
      { name: "viewport", content: "width=device-width, initial-scale=1" },
      { title: "Habitat" },
    ],
    links: [{ rel: "stylesheet", href: appCss }],
  }),
  // PostHog's key and region come from the Worker's vars. Loaded once, on the
  // server render, and sent to the browser with the page.
  loader: () => getPostHogConfig(),
  staleTime: Infinity,
  // setupRouterSsrQueryIntegration (router.tsx) wraps the tree in the
  // QueryClientProvider.
  shellComponent: RootDocument,
});

function RootDocument({ children }: { children: React.ReactNode }) {
  const posthogConfig = Route.useLoaderData();
  return (
    <html lang="en">
      <head>
        <HeadContent />
      </head>
      <body className="bg-background text-foreground antialiased">
        <PostHogProvider config={posthogConfig}>
          {children}
          <Toaster />
          {import.meta.env.DEV && (
            <TanStackDevtools
              config={{ position: "bottom-right" }}
              plugins={[
                {
                  name: "Tanstack Router",
                  render: <TanStackRouterDevtoolsPanel />,
                },
                TanStackQueryDevtools,
              ]}
            />
          )}
        </PostHogProvider>
        <Scripts />
      </body>
    </html>
  );
}
