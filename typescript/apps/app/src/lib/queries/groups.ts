import { queryOptions } from "@tanstack/react-query";
import { FIVE_MINUTES_MS } from "@/integrations/tanstack-query/root-provider";
import {
  getGroup,
  getGroupMemberCount,
  getMyGroupProfile,
  listMyGroups,
  listMyInvites,
} from "@/server/fns/groups";

// Groups: the member's groups, invites and profiles.
// Query options are shared between route loaders (which ensure them) and
// the components that read them, so both use the same cache entries.

export const myGroupsQuery = queryOptions({
  queryKey: ["groups"],
  staleTime: FIVE_MINUTES_MS,
  queryFn: () => listMyGroups(),
});

export const groupQuery = (org: string) =>
  queryOptions({
    queryKey: ["group", org],
    staleTime: FIVE_MINUTES_MS,
    queryFn: () => getGroup({ data: { org } }),
  });

export const groupMemberCountQuery = (org: string) =>
  queryOptions({
    queryKey: ["group", org, "memberCount"],
    staleTime: FIVE_MINUTES_MS,
    queryFn: () => getGroupMemberCount({ data: { org } }),
  });

export const myInvitesQuery = queryOptions({
  queryKey: ["invites"],
  queryFn: () => listMyInvites(),
});

export const myGroupProfileQuery = (org: string) =>
  queryOptions({
    queryKey: ["myGroupProfile", org],
    staleTime: FIVE_MINUTES_MS,
    queryFn: () => getMyGroupProfile({ data: { org } }),
  });

// groupLabel is what to call a group: its name, else its DID.
export function groupLabel(group: { did: string; name: string | null }) {
  return group.name?.trim() || group.did;
}
