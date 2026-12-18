import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { Badge, toast } from "internal/components/ui";
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import { slackConnectorQuery } from "@/lib/queries/connectors";
import {
  linkSlackIdentities,
  type SlackConnectorView,
} from "@/server/fns/slackConnector";

// The Slack connector: the admin authorizes the connectors and installs a
// Slack app into the workspace on pear's consent page (the org's own app or
// Habitat's, which pear keeps), then links the workspace's users to members.
export function SlackConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(slackConnectorQuery({ org }));
  return (
    <section className="flex flex-col gap-6" data-testid="slack-connector">
      <div className="flex items-center gap-2">
        <h2 className="text-lg font-medium">Slack</h2>
        {data.connected ? (
          <Badge data-testid="slack-status">Running</Badge>
        ) : (
          <Badge variant="outline" data-testid="slack-status">
            Not running
          </Badge>
        )}
      </div>
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
        {data.sharedApp ? (
          <>
            <dt className="text-muted-foreground">Events</dt>
            <dd data-testid="slack-shared-app">
              Habitat's Slack app delivers this workspace's events.
            </dd>
          </>
        ) : (
          <>
            <dt className="text-muted-foreground">
              Events Request URL, for your own Slack app
            </dt>
            <dd className="font-mono break-all" data-testid="slack-request-url">
              {data.requestUrl}
            </dd>
          </>
        )}
      </dl>
      {data.connected ? (
        <ConnectedSlack org={org} view={data} />
      ) : (
        <p
          className="text-muted-foreground text-sm"
          data-testid="slack-next-step"
        >
          {data.available
            ? "Authorize the connectors above and install the Slack app into your workspace on Habitat's consent page."
            : "Habitat has no Slack app for this organization yet. An admin adds the organization's own on Habitat's client page."}
        </p>
      )}
    </section>
  );
}

function ConnectedSlack({
  org,
  view,
}: {
  org: string;
  view: SlackConnectorView;
}) {
  const queryClient = useQueryClient();
  const link = useMutation({
    mutationFn: (identities: Record<string, string>) =>
      linkSlackIdentities({ data: { org, identities } }),
    onSuccess: () => {
      toast.add({
        type: "success",
        title: "Links saved",
        description: "Access updates shortly.",
      });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "slack", org],
      });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't save",
        description: e.message,
      }),
  });
  return (
    <LinkSourceUsers
      org={org}
      users={view.users}
      error={view.usersError}
      identities={view.identities}
      saving={link.isPending}
      onSave={(identities) => link.mutate(identities)}
    />
  );
}
