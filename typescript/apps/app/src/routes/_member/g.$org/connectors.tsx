import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import { Badge, toast } from "internal/components/ui";
import { z } from "zod";
import {
  EmptyState,
  PageBody,
  PageHeader,
} from "@/components/shell/PageHeader";
import {
  connectorsQuery,
  referenceConnectorQuery,
} from "@/lib/queries/connectors";
import type { ConnectorsNotice } from "@/server/fns/auth";
import { groupQuery } from "@/lib/queries/groups";
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import { DriveConnector } from "@/components/connectors/DriveConnector";
import { GitHubConnector } from "@/components/connectors/GitHubConnector";
import { SlackConnector } from "@/components/connectors/SlackConnector";
import { AuthorizeConnectors } from "@/components/connectors/AuthorizeConnectors";
import {
  linkReferenceIdentities,
  type ReferenceConnectorView,
} from "@/server/fns/connectors";

// Connectors: outside sources mirrored into the group's spaces, with the
// source's own access: Slack, GitHub, Google Drive, and the reference connector over the fake
// chat source. The page is dev-only while connectors are in development.
// An admin turns them on by authorizing the group with their credential
// scopes (connecting the sources at pear's consent page), then links the
// source's users to members. completeOAuth comes back here with what it
// couldn't do (kept, missing).

export const Route = createFileRoute("/_member/g/$org/connectors")({
  validateSearch: z.object({
    kept: z.string().optional(),
    missing: z.string().optional(),
  }),
  loader: ({ context, params }) =>
    context.queryClient.ensureQueryData(groupQuery({ org: params.org })),
  component: ConnectorsPage,
});

function ConnectorsPage() {
  const { org } = Route.useParams();
  const notice = Route.useSearch();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));

  return (
    <>
      <PageHeader
        title="Connectors"
        description="Mirror an outside source into the group, with the source's own access"
      />
      <PageBody>
        {group.can.configureConnectors ? (
          <ConnectorSections org={org} notice={notice} />
        ) : (
          <EmptyState title="Connectors are managed by admins">
            Your roles don't let you configure this group's connectors.
          </EmptyState>
        )}
      </PageBody>
    </>
  );
}

// ConnectorSections shows the connectors this deployment runs.
function ConnectorSections({
  org,
  notice,
}: {
  org: string;
  notice: ConnectorsNotice;
}) {
  const { data } = useSuspenseQuery(connectorsQuery({ org }));
  const has = (id: string) => data.connectors.some((c) => c.id === id);
  return (
    <div className="flex flex-col gap-12">
      <AuthorizeConnectors
        org={org}
        connectors={data.connectors}
        notice={notice}
      />
      {has("slack") && <SlackConnector org={org} />}
      {has("github") && <GitHubConnector org={org} />}
      {has("drive") && <DriveConnector org={org} />}
      {has("reference") && <ReferenceConnector org={org} />}
    </div>
  );
}

function ReferenceConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(referenceConnectorQuery({ org }));
  return (
    <section className="flex flex-col gap-6" data-testid="reference-connector">
      <div className="flex items-center gap-2">
        <h2 className="text-lg font-medium">Reference chat</h2>
        {data.added ? (
          <Badge data-testid="connector-status">Running</Badge>
        ) : (
          <Badge variant="outline" data-testid="connector-status">
            Not running
          </Badge>
        )}
      </div>
      {data.added ? (
        <AddedConnector org={org} view={data} />
      ) : (
        <p className="text-muted-foreground text-sm">
          Authorize the connectors above, and connect the reference chat on
          Habitat's consent page with the source's host, API key and webhook
          secret. They're kept in Habitat's credential store; the connector
          never sees them.
        </p>
      )}
    </section>
  );
}

function AddedConnector({
  org,
  view,
}: {
  org: string;
  view: ReferenceConnectorView;
}) {
  const queryClient = useQueryClient();
  const link = useMutation({
    mutationFn: (identities: Record<string, string>) =>
      linkReferenceIdentities({ data: { org, identities } }),
    onSuccess: () => {
      toast.add({
        type: "success",
        title: "Links saved",
        description: "Access updates shortly.",
      });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "reference", org],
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
    <div className="flex flex-col gap-6">
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
        <dt className="text-muted-foreground">Connection</dt>
        <dd className="font-mono">{view.connection}</dd>
        <dt className="text-muted-foreground">Webhook URL</dt>
        <dd className="font-mono break-all" data-testid="connector-webhook-url">
          {view.webhookUrl}
        </dd>
      </dl>
      <LinkSourceUsers
        org={org}
        users={view.sourceUsers}
        error={view.sourceError}
        identities={view.identities}
        saving={link.isPending}
        onSave={(identities) => link.mutate(identities)}
      />
    </div>
  );
}
