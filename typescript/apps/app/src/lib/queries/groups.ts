import { queryOptions } from "@tanstack/react-query";
import { FIVE_MINUTES_MS } from "@/integrations/tanstack-query/root-provider";
import {
  getGroup,
  getGroupMemberCount,
  getMyGroupProfile,
  hasGroupContent,
  listMyGroups,
  listMyInvites,
} from "@/server/fns/groups";
import { serverFnQueryOptions } from "./serverFn";

// Groups: the member's groups, invites and profiles.
// Query options are shared between route loaders (which ensure them) and
// the components that read them, so both use the same cache entries.

export const myGroupsQuery = queryOptions({
  queryKey: ["groups"],
  staleTime: FIVE_MINUTES_MS,
  queryFn: () => listMyGroups(),
});

export const groupQuery = serverFnQueryOptions(getGroup, {
  queryKey: ({ org }) => ["group", org],
  staleTime: FIVE_MINUTES_MS,
});

export const groupMemberCountQuery = serverFnQueryOptions(getGroupMemberCount, {
  queryKey: ({ org }) => ["group", org, "memberCount"],
  staleTime: FIVE_MINUTES_MS,
});

export const groupHasContentQuery = serverFnQueryOptions(hasGroupContent, {
  queryKey: ({ org }) => ["group", org, "hasContent"],
});

export const myInvitesQuery = queryOptions({
  queryKey: ["invites"],
  queryFn: () => listMyInvites(),
});

export const myGroupProfileQuery = serverFnQueryOptions(getMyGroupProfile, {
  queryKey: ({ org }) => ["myGroupProfile", org],
  staleTime: FIVE_MINUTES_MS,
});

// groupLabel is what to call a group: its name, else its DID.
export function groupLabel(group: { did: string; name: string | null }) {
  return group.name?.trim() || group.did;
}
