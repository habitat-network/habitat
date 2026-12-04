import { createFileRoute, Outlet, redirect } from "@tanstack/react-router";
import { groupQuery, myGroupsQuery } from "@/lib/queries/groups";

// Layout for one group's pages. The app must hold the group's own
// credential before the member sees anything about it, so a group of theirs
// that isn't connected sends them to Organizations to connect it. So does
// one whose credential turns out not to refresh: getGroup uses it, and the
// app forgets it and redirects (OrgNotConnected). It loads the group (and
// whether the member belongs to it: getGroup fails NotAMember otherwise).
export const Route = createFileRoute("/_member/g/$org")({
  beforeLoad: async ({ context, params }) => {
    const groups = await context.queryClient.ensureQueryData(myGroupsQuery);
    const mine = groups.find((g) => g.did === params.org);
    if (mine && !mine.connected) throw redirect({ to: "/organizations" });
  },
  loader: ({ context, params }) =>
    context.queryClient.ensureQueryData(groupQuery({ org: params.org })),
  component: GroupLayout,
  errorComponent: ({ error }) => (
    <div className="p-8">
      <h1 className="text-lg font-semibold">Couldn't open this group</h1>
      <p className="mt-1 text-sm text-muted-foreground">
        {error instanceof Error ? error.message : String(error)}
      </p>
    </div>
  ),
});

function GroupLayout() {
  return <Outlet />;
}
