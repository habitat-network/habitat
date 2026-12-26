import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import { toast } from "internal/components/ui";
import { useEffect, useState, type ReactNode } from "react";
import { z } from "zod";
import {
  EmptyState,
  PageBody,
  PageHeader,
} from "@/components/shell/PageHeader";
import {
  connectorsQuery,
  notionConnectorQuery,
  referenceConnectorQuery,
  salesforceConnectorQuery,
} from "@/lib/queries/connectors";
import type { ConnectReturn } from "@/lib/connectReturn";
import type { ConnectorId } from "@/server/connectors/catalog";
import type { ConnectorsNotice } from "@/server/connectors/setup";
import { groupQuery } from "@/lib/queries/groups";
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import { DriveConnector } from "@/components/connectors/DriveConnector";
import { GitHubConnector } from "@/components/connectors/GitHubConnector";
import { GongConnector } from "@/components/connectors/GongConnector";
import { NotionConnector } from "@/components/connectors/NotionConnector";
import { SalesforceConnector } from "@/components/connectors/SalesforceConnector";
import { SlackConnector } from "@/components/connectors/SlackConnector";
import { ConnectorSetup } from "@/components/connectors/ConnectorSetup";
import {
  linkReferenceIdentities,
  type ReferenceConnectorView,
} from "@/server/fns/connectors";

// Connectors: outside sources mirrored into the group's spaces, with the
// source's own access: Slack, GitHub, Google Drive, Gong, and the reference connector over the
// fake chat source. The page is dev-only while connectors are in development.
// An admin sets up one at a time (connecting the source at pear's consent
// page), then links the source's users to members. completeOAuth comes back
// here with the connector and what went wrong with it, if anything did
// (connector, problem).
//
// Notion and Salesforce read with the members' own connections, so every
// member sees their sections, admin or not: they connect their account on
// pear's connection page, which comes back here with the connection it made
// (connection, provider) or why it couldn't (error), and the connector it was
// for. Only admins see the rest.

export const Route = createFileRoute("/_member/g/$org/connectors")({
  validateSearch: z.object({
    connector: z.custom<ConnectorId>().optional(),
    problem: z
      .enum(["kept", "notGranted", "noConnection", "notStarted"])
      .optional(),
    connection: z.string().optional(),
    provider: z.string().optional(),
    error: z.string().optional(),
  }),
  loader: ({ context, params }) =>
    context.queryClient.ensureQueryData(groupQuery({ org: params.org })),
  component: ConnectorsPage,
});

function ConnectorsPage() {
  const { org } = Route.useParams();
  const { connector, problem, connection, error } = Route.useSearch();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));
  const navigate = Route.useNavigate();
  const returned: ConnectReturn = { connector, connection, error };
  // Drop pear's answer from the URL once shown, so a reload doesn't show it
  // again.
  const onReturnHandled = () =>
    void navigate({
      search: (s) => ({
        ...s,
        connector: undefined,
        connection: undefined,
        provider: undefined,
        error: undefined,
      }),
      replace: true,
    });
  // The same for the notice of a setup.
  const onNoticeShown = () =>
    void navigate({
      search: (s) => ({ ...s, connector: undefined, problem: undefined }),
      replace: true,
    });
  const memberProps = { org, returned, onReturnHandled };

  return (
    <>
      <PageHeader
        title="Connectors"
        description="Mirror an outside source into the group, with the source's own access"
      />
      <PageBody>
        {group.can.configureConnectors ? (
          <ConnectorSections
            key={org}
            org={org}
            returnedNotice={{ connector, problem }}
            onNoticeShown={onNoticeShown}
            member={memberProps}
          />
        ) : (
          <MemberConnectors {...memberProps} />
        )}
      </PageBody>
    </>
  );
}

// What the sections of connectors with members' own connections take.
interface MemberProps {
  org: string;
  returned: ConnectReturn;
  onReturnHandled: () => void;
}

// SECTIONS is what each connector shows below its heading (ConnectorSetup).
const SECTIONS: Record<ConnectorId, (props: MemberProps) => ReactNode> = {
  slack: ({ org }) => <SlackConnector org={org} />,
  github: ({ org }) => <GitHubConnector org={org} />,
  drive: ({ org }) => <DriveConnector org={org} />,
  gong: ({ org }) => <GongConnector org={org} />,
  notion: (props) => <NotionConnector {...props} />,
  salesforce: (props) => <SalesforceConnector {...props} />,
  reference: ({ org }) => <ReferenceConnector org={org} />,
};

// ConnectorSections shows the connectors this deployment runs, with the notice
// of the setup the admin just came back from until they leave the page.
function ConnectorSections({
  org,
  returnedNotice,
  onNoticeShown,
  member,
}: {
  org: string;
  returnedNotice: ConnectorsNotice;
  onNoticeShown: () => void;
  member: MemberProps;
}) {
  const { data } = useSuspenseQuery(connectorsQuery({ org }));
  const [notice] = useState(returnedNotice);
  useEffect(() => {
    if (returnedNotice.problem) onNoticeShown();
  }, [returnedNotice.problem, onNoticeShown]);
  return (
    <div className="flex flex-col gap-12">
      {data.connectors.map((connector) => (
        <div key={connector.id} className="flex flex-col gap-4">
          <ConnectorSetup
            org={org}
            connector={connector}
            problem={
              notice.connector === connector.id ? notice.problem : undefined
            }
          />
          {SECTIONS[connector.id](member)}
        </div>
      ))}
    </div>
  );
}

// MemberConnectors is what a member who can't configure connectors sees:
// the connectors that read with members' own connections (Notion,
// Salesforce), when the deployment runs them.
function MemberConnectors(member: MemberProps) {
  const { org } = member;
  const { data: notion } = useSuspenseQuery(notionConnectorQuery({ org }));
  const { data: salesforce } = useSuspenseQuery(
    salesforceConnectorQuery({ org }),
  );
  if (!notion.enabled && !salesforce.enabled) {
    return (
      <EmptyState title="Connectors are managed by admins">
        Your roles don't let you configure this group's connectors.
      </EmptyState>
    );
  }
  return (
    <div className="flex flex-col gap-12">
      {notion.enabled && <NotionConnector {...member} />}
      {salesforce.enabled && <SalesforceConnector {...member} />}
    </div>
  );
}

function ReferenceConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(referenceConnectorQuery({ org }));
  return (
    <section className="flex flex-col gap-6" data-testid="reference-connector">
      {data.added ? (
        <AddedConnector org={org} view={data} />
      ) : (
        <p className="text-muted-foreground text-sm">
          Set up Reference chat above, and connect it on Habitat's consent page
          with the source's host, API key and webhook secret. They're kept in
          Habitat's credential store; the connector never sees them.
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
