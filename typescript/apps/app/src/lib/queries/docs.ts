import { queryOptions } from "@tanstack/react-query";
import {
  getDocOrgAccess,
  getDocSummary,
  listComments,
  listDocAccess,
  listDocs,
} from "@/server/fns/docs";
import { serverFnQueryOptions } from "./serverFn";

// Docs: the list, and one doc's summary, sharing and comments.
// Query options are shared between route loaders (which ensure them) and
// the components that read them, so both use the same cache entries.

export const docsQuery = serverFnQueryOptions(listDocs, {
  queryKey: ({ org }) => ["docs", org],
});

export const docSummaryQuery = serverFnQueryOptions(getDocSummary, {
  queryKey: ({ org, docId }) => ["docSummary", org, docId],
});

export const docAccessQuery = serverFnQueryOptions(listDocAccess, {
  queryKey: ({ org, docId }) => ["docAccess", org, docId],
});

export const docOrgAccessQuery = (org: string, docId: string) =>
  queryOptions({
    queryKey: ["docOrgAccess", org, docId],
    queryFn: async () =>
      (await getDocOrgAccess({ data: { org, docId } })) ?? ("none" as const),
  });

export const commentsQuery = serverFnQueryOptions(listComments, {
  queryKey: ({ org, docId }) => ["comments", org, docId],
});
