import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { Badge, toast } from "internal/components/ui";
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import { githubConnectorQuery } from "@/lib/queries/connectors";
import {
  linkGitHubIdentities,
  type GitHubConnectorView,
} from "@/server/fns/githubConnector";

// The GitHub connector: the admin authorizes the connectors and installs a
// GitHub App on the organization on pear's consent page (the org's own App
// or Habitat's, which pear keeps), then links the organization's users to
// members.
export function GitHubConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(githubConnectorQuery({ org }));
  return (
    <section className="flex flex-col gap-6" data-testid="github-connector">
      <div className="flex items-center gap-2">
        <h2 className="text-lg font-medium">GitHub</h2>
        {data.connected ? (
          <Badge data-testid="github-status">Running</Badge>
        ) : (
          <Badge variant="outline" data-testid="github-status">
            Not running
          </Badge>
        )}
      </div>
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
        {data.sharedApp ? (
          <>
            <dt className="text-muted-foreground">Events</dt>
            <dd data-testid="github-shared-app">
              Habitat's GitHub App delivers this organization's webhooks.
            </dd>
          </>
        ) : (
          <>
            <dt className="text-muted-foreground">
              Webhook URL, for your own GitHub App
            </dt>
            <dd
              className="font-mono break-all"
              data-testid="github-webhook-url"
            >
              {data.webhookUrl}
            </dd>
          </>
        )}
      </dl>
      {data.connected ? (
        <ConnectedGitHub org={org} view={data} />
      ) : (
        <p
          className="text-muted-foreground text-sm"
          data-testid="github-next-step"
        >
          {data.available
            ? "Authorize the connectors above and install the GitHub App on your organization on Habitat's consent page."
            : "Habitat has no GitHub App for this organization yet. An admin adds the organization's own on Habitat's client page."}
        </p>
      )}
    </section>
  );
}

function ConnectedGitHub({
  org,
  view,
}: {
  org: string;
  view: GitHubConnectorView;
}) {
  const queryClient = useQueryClient();
  const link = useMutation({
    mutationFn: (identities: Record<string, string>) =>
      linkGitHubIdentities({ data: { org, identities } }),
    onSuccess: () => {
      toast.add({
        type: "success",
        title: "Links saved",
        description: "Access updates shortly.",
      });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "github", org],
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
