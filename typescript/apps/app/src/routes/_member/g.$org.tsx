import { useMutation, useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, Outlet, redirect } from "@tanstack/react-router";
import { Button, toast } from "internal/components/ui";
import { KeyRound } from "lucide-react";
import { groupLabel, groupQuery, myGroupsQuery } from "@/lib/queries/groups";
import { startManageConnect } from "@/server/fns/auth";
import type { GroupCapabilities } from "@/server/groups";

// Layout for one group's pages. The app must hold the group's own
// credential before the member sees anything about it, so a group of theirs
// that isn't connected sends them to Organizations to connect it. It loads
// the group (and whether the member belongs to it: getGroup fails NotAMember
// otherwise).
export const Route = createFileRoute("/_member/g/$org")({
  beforeLoad: async ({ context, params }) => {
    const groups = await context.queryClient.ensureQueryData(myGroupsQuery);
    const mine = groups.find((g) => g.did === params.org);
    if (mine && !mine.connected) throw redirect({ to: "/organizations" });
  },
  loader: ({ context, params }) =>
    context.queryClient.ensureQueryData(groupQuery(params.org)),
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
  const { org } = Route.useParams();
  const { data: group } = useSuspenseQuery(groupQuery(org));
  return (
    <>
      {!group.managing && canManage(group.can) && (
        <ManageBanner org={org} name={groupLabel(group)} />
      )}
      <Outlet />
    </>
  );
}

// canManage is whether the member may change any of the group's own
// records, which the app writes through a group session they approve.
function canManage(can: GroupCapabilities): boolean {
  return can.invite || can.assignRoles || can.editAbout || can.editRoles;
}

// ManageBanner asks a member who may manage an org.atgrp group to approve a
// group session for it: the app writes the group's profile, roles,
// memberships and invites with it, and pear limits it to their roles.
function ManageBanner({ org, name }: { org: string; name: string }) {
  const connect = useMutation({
    mutationFn: () => startManageConnect({ data: { org } }),
    onSuccess: ({ redirectUrl }) => {
      window.location.href = redirectUrl;
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't start managing the group",
        description: e.message,
      }),
  });
  return (
    <div className="flex items-center gap-3 border-b bg-muted/50 px-4 py-2 text-sm">
      <KeyRound className="size-4 shrink-0 text-muted-foreground" />
      <p className="flex-1">
        To change {name}'s profile, roles or members here, approve this app to
        manage it for you.
      </p>
      <Button
        size="sm"
        onClick={() => connect.mutate()}
        disabled={connect.isPending}
      >
        Manage group
      </Button>
    </div>
  );
}
