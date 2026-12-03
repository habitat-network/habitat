import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { createFileRoute, Link } from "@tanstack/react-router";
import { OrgAvatar } from "internal";
import { Plus } from "lucide-react";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemMedia,
  ItemTitle,
  toast,
} from "internal/components/ui";
import { PageBody, PageHeader } from "@/components/shell/PageHeader";
import {
  groupLabel,
  groupQuery,
  myGroupsQuery,
  myInvitesQuery,
} from "@/lib/queries/groups";
import { startCreateGroup, startGroupConnect } from "@/server/fns/auth";
import { acceptInvite, disconnectOrg, leaveGroup } from "@/server/fns/groups";

// Organizations: the one place to manage the groups the member is part of.
// It lists their pending invites and every group they belong to. A group is
// connected when the member has approved the app to act as the group for
// them (so the switcher lists it and its pages work), and each member
// connects or disconnects it here for themselves.

export const Route = createFileRoute("/_member/organizations")({
  // The groups are read fresh: a group page that found its credential gone
  // sends the member here, and the cached list still calls it connected.
  loader: ({ context }) =>
    Promise.all([
      context.queryClient.fetchQuery({ ...myGroupsQuery, staleTime: 0 }),
      context.queryClient.ensureQueryData(myInvitesQuery),
    ]),
  component: OrganizationsPage,
});

function OrganizationsPage() {
  const queryClient = useQueryClient();
  const { data: groups } = useSuspenseQuery(myGroupsQuery);
  const { data: invites } = useSuspenseQuery(myInvitesQuery);

  const refresh = (org?: string) =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: myGroupsQuery.queryKey }),
      queryClient.invalidateQueries({ queryKey: myInvitesQuery.queryKey }),
      org
        ? queryClient.invalidateQueries({ queryKey: groupQuery(org).queryKey })
        : undefined,
    ]);

  const join = useMutation({
    mutationFn: (i: { org: string; invite: string }) =>
      acceptInvite({ data: { org: i.org, invite: i.invite } }),
    // Joining goes straight on to connecting the group.
    onSuccess: ({ redirectUrl }) => {
      window.location.href = redirectUrl;
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't join",
        description: e.message,
      }),
  });
  const connect = useMutation({
    mutationFn: (org: string) => startGroupConnect({ data: { org } }),
    onSuccess: ({ redirectUrl }) => {
      window.location.href = redirectUrl;
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't connect the group",
        description: e.message,
      }),
  });
  // Creating a group has the member approve the app for it, so they come
  // back already connected.
  const create = useMutation({
    mutationFn: () => startCreateGroup(),
    onSuccess: ({ redirectUrl }) => {
      window.location.href = redirectUrl;
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't create the organization",
        description: e.message,
      }),
  });
  const disconnect = useMutation({
    mutationFn: (org: string) => disconnectOrg({ data: { org } }),
    onSuccess: (_, org) => refresh(org),
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't disconnect the group",
        description: e.message,
      }),
  });
  const leave = useMutation({
    mutationFn: (org: string) => leaveGroup({ data: { org } }),
    onSuccess: (_, org) => refresh(org),
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't leave the group",
        description: e.message,
      }),
  });

  return (
    <>
      <PageHeader
        title="Organizations"
        description="Your invites and the groups you belong to"
      >
        <Button onClick={() => create.mutate()} disabled={create.isPending}>
          <Plus />
          Create
        </Button>
      </PageHeader>
      <PageBody className="flex max-w-3xl flex-col gap-6">
        <Card>
          <CardHeader>
            <CardTitle>Your invites</CardTitle>
            <CardDescription>Groups that have invited you.</CardDescription>
          </CardHeader>
          <CardContent>
            {invites.length === 0 ? (
              <p className="text-sm text-muted-foreground">
                No pending invites.
              </p>
            ) : (
              <ItemGroup className="gap-2">
                {invites.map((i) => (
                  <Item key={i.id} variant="outline">
                    <ItemMedia>
                      <OrgAvatar did={i.org} name={i.orgName ?? undefined} />
                    </ItemMedia>
                    <ItemContent>
                      <ItemTitle>{i.orgName ?? i.org}</ItemTitle>
                      <ItemDescription>Join as a member</ItemDescription>
                    </ItemContent>
                    <ItemActions>
                      <Button
                        disabled={join.isPending}
                        onClick={() => join.mutate(i)}
                      >
                        Accept
                      </Button>
                    </ItemActions>
                  </Item>
                ))}
              </ItemGroup>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>Your organizations</CardTitle>
            <CardDescription>
              Connect an organization to use it in this app. The app acts for
              you in it, with what your roles allow.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <ItemGroup className="gap-2">
              {groups.length === 0 && (
                <p className="text-sm text-muted-foreground">
                  You're not in any organizations yet. Use Create to start one.
                </p>
              )}
              {groups.map((g) => (
                <Item key={g.did} variant="outline">
                  <ItemMedia>
                    <OrgAvatar did={g.did} name={g.name ?? undefined} />
                  </ItemMedia>
                  <ItemContent>
                    <ItemTitle>
                      {g.connected ? (
                        <Link
                          to="/g/$org/files"
                          params={{ org: g.did }}
                          className="hover:underline"
                        >
                          {groupLabel(g)}
                        </Link>
                      ) : (
                        groupLabel(g)
                      )}
                      <Badge variant={g.connected ? "default" : "outline"}>
                        {g.connected ? "Connected" : "Not connected"}
                      </Badge>
                    </ItemTitle>
                    <ItemDescription className="break-all">
                      {g.did}
                    </ItemDescription>
                  </ItemContent>
                  <ItemActions>
                    {g.connected ? (
                      <Button
                        variant="outline"
                        disabled={disconnect.isPending}
                        onClick={() => disconnect.mutate(g.did)}
                      >
                        Disconnect
                      </Button>
                    ) : (
                      <Button
                        disabled={connect.isPending}
                        onClick={() => connect.mutate(g.did)}
                      >
                        Connect
                      </Button>
                    )}
                    <Button
                      variant="ghost"
                      disabled={leave.isPending}
                      onClick={() => leave.mutate(g.did)}
                    >
                      Leave
                    </Button>
                  </ItemActions>
                </Item>
              ))}
            </ItemGroup>
          </CardContent>
        </Card>
      </PageBody>
    </>
  );
}
