import { createFileRoute, redirect } from "@tanstack/react-router";
import { myGroupsQuery } from "@/lib/queries/groups";

// The home page is the member's first connected group, or managing organizations if they have
// none yet.
export const Route = createFileRoute("/_member/")({
  beforeLoad: async ({ context }) => {
    const groups = await context.queryClient.ensureQueryData(myGroupsQuery);
    const first = groups.find((g) => g.connected);
    if (!first) throw redirect({ to: "/organizations" });
    throw redirect({ to: "/g/$org/files", params: { org: first.did } });
  },
});
