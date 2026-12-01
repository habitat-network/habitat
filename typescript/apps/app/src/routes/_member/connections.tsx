import { useQueryClient, useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import { UserAvatar } from "internal";
import {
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
} from "internal/components/ui";
import { AppWindow } from "lucide-react";
import { PageBody, PageHeader } from "@/components/shell/PageHeader";
import { connectedAppsQuery } from "@/lib/queries/mcp";
import { signOut } from "@/server/fns/auth";

// Connections: the member's account and the
// apps they've authorized to act for them.

export const Route = createFileRoute("/_member/connections")({
  loader: ({ context }) =>
    Promise.all([context.queryClient.ensureQueryData(connectedAppsQuery)]),
  component: ConnectionsPage,
});

const dateFormat = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  year: "numeric",
});

function ConnectionsPage() {
  const { member } = Route.useRouteContext();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { data: apps } = useSuspenseQuery(connectedAppsQuery);

  return (
    <>
      <PageHeader
        title="Connections"
        description="Your account and the apps you've authorized"
      />
      <PageBody className="flex max-w-3xl flex-col gap-6">
        <Card>
          <CardHeader>
            <CardTitle>Account</CardTitle>
          </CardHeader>
          <CardContent>
            <Item variant="outline">
              <ItemMedia>
                <UserAvatar
                  actor={{
                    did: member.did,
                    handle: member.handle ?? undefined,
                  }}
                />
              </ItemMedia>
              <ItemContent>
                <ItemTitle>
                  {member.handle ? `@${member.handle}` : member.did}
                </ItemTitle>
                <ItemDescription className="break-all">
                  {member.did}
                </ItemDescription>
              </ItemContent>
              <ItemActions>
                <Button
                  variant="outline"
                  onClick={async () => {
                    await signOut();
                    queryClient.clear();
                    await navigate({ to: "/login" });
                  }}
                >
                  Sign out
                </Button>
              </ItemActions>
            </Item>
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>Organizations</CardTitle>
            <CardDescription>
              Your invites and the groups you belong to.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <Button render={<Link to="/organizations" />} variant="outline">
              Manage organizations
            </Button>
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>Authorized apps</CardTitle>
            <CardDescription>
              Apps you've signed in to with your Habitat account.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <ItemGroup className="gap-2">
              {apps.length === 0 && (
                <p className="text-sm text-muted-foreground">No apps yet.</p>
              )}
              {apps.map((a) => (
                <Item key={a.clientID} variant="outline">
                  <ItemMedia variant="icon">
                    {a.logoUri ? (
                      <img src={a.logoUri} alt="" className="size-5" />
                    ) : (
                      <AppWindow />
                    )}
                  </ItemMedia>
                  <ItemContent>
                    <ItemTitle>{a.name}</ItemTitle>
                    <ItemDescription className="break-all">
                      {a.clientUri} · last used{" "}
                      {dateFormat.format(new Date(a.lastUsed))}
                    </ItemDescription>
                  </ItemContent>
                </Item>
              ))}
            </ItemGroup>
          </CardContent>
        </Card>
      </PageBody>
    </>
  );
}
