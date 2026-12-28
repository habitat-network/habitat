import { type QueryKey, queryOptions } from "@tanstack/react-query";

// serverFnQueryOptions makes the query options for a server function: given
// the function's input, a query whose key is made from that input and whose
// result is what the function returns.
export const serverFnQueryOptions =
  <A, R, TQueryKey extends QueryKey>(
    fn: (args: { data: A }) => Promise<R>,
    opt: {
      queryKey: (data: A) => TQueryKey;
      staleTime?: number;
      gcTime?: number;
      retry?: boolean;
    },
  ) =>
  (data: A) =>
    queryOptions({
      queryKey: opt.queryKey(data),
      queryFn: () => fn({ data }),
      staleTime: opt.staleTime,
      gcTime: opt.gcTime,
      retry: opt.retry,
    });
