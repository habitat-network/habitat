import { QueryClient } from "@tanstack/react-query";

// Data stays fresh for 30s, so moving between pages (and the SSR hydration
// that follows a first load) reuses what's cached instead of refetching on
// every mount. Mutations invalidate the keys they change, and polled queries
// (see refetchInterval) refetch on their own schedule regardless of this.
// gcTime stays at the 5 minute default, which is already longer than staleTime.
export const DEFAULT_STALE_TIME_MS = 30_000;

export function getContext() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { staleTime: DEFAULT_STALE_TIME_MS },
    },
  });

  return {
    queryClient,
  };
}
export default function TanstackQueryProvider() {}
