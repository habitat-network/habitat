import { FIVE_MINUTES_MS } from "@/integrations/tanstack-query/root-provider";
import {
  getRolesAndPermissions,
  listGroupInvites,
  listGroupMembers,
} from "@/server/fns/manage";
import { serverFnQueryOptions } from "./serverFn";

// Members: a group's roster, outstanding invites and roles.
// Query options are shared between route loaders (which ensure them) and
// the components that read them, so both use the same cache entries.

export const membersQuery = serverFnQueryOptions(listGroupMembers, {
  queryKey: ({ org }) => ["members", org],
  staleTime: FIVE_MINUTES_MS,
});

export const groupInvitesQuery = serverFnQueryOptions(listGroupInvites, {
  queryKey: ({ org }) => ["groupInvites", org],
});

export const rolesQuery = serverFnQueryOptions(getRolesAndPermissions, {
  queryKey: ({ org }) => ["roles", org],
  staleTime: FIVE_MINUTES_MS,
});
