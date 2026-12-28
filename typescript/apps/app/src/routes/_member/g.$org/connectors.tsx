import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, notFound, useRouter } from "@tanstack/react-router";
import { useEffect, useState, type ReactNode } from "react";
import { z } from "zod";
import {
  ConnectorSetup,
  SetupNotice,
} from "@/components/connectors/ConnectorSetup";
import { GongConnector } from "@/components/connectors/GongConnector";
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import { NotionConnector } from "@/components/connectors/NotionConnector";
import {
  ConnectorBoundary,
  ReadFailure,
} from "@/components/connectors/ReadFailure";
import { SalesforceConnector } from "@/components/connectors/SalesforceConnector";
import { SourceConnector } from "@/components/connectors/SourceConnector";
import { useLinkUsers } from "@/components/connectors/SourceConnectorCard";
import {
  EmptyState,
  PageBody,
  PageHeader,
} from "@/components/shell/PageHeader";
import {
  type ConnectorId,
  failureText,
  isKnownStatus,
  type ListedConnector,
  PROBLEMS,
  type SetupProblem,
  STATE_UNREADABLE,
  UNREACHABLE,
} from "@/lib/connectors";
import type { ConnectReturn } from "@/lib/connectReturn";
import {
  connectorsQuery,
  sourceConnectorQuery,
} from "@/lib/queries/connectors";
import { groupQuery } from "@/lib/queries/groups";
import type { SourceConnectorView } from "@/server/connectorViews";

// Connectors: outside sources mirrored into the group's spaces, with the
// source's own access. Another service runs them, and the page is there only
// where the deployment names one (APP_CONNECTORS_URL).
// An admin sets up one at a time (connecting the source at pear's consent
// page), then links the source's users to members. The service sends them back
// here with the connector and what went wrong with it, if anything did
// (connector, problem).
//
// Notion and Salesforce read with the members' own connections, so every
// member sees their sections, admin or not: they connect their account on
// pear's connection page, which comes back here with the connection it made
// (connection, provider) or why it couldn't (error), and the connector it was
// for. Only admins see the rest.

export const Route = createFileRoute("/_member/g/$org/connectors")({
  // Others write this URL, so what doesn't fit is no reason to show nothing.
  validateSearch: z.object({
    connector: z.string().optional().catch(undefined),
    // One this app doesn't know is a setup that failed all the same.
    problem: z.enum(PROBLEMS).optional().catch("failed"),
    connection: z.string().optional().catch(undefined),
    provider: z.string().optional().catch(undefined),
    error: z.string().optional().catch("failed"),
  }),
  loader: async ({ context: { queryClient }, params: { org } }) => {
    const group = await queryClient.ensureQueryData(groupQuery({ org }));
    if (!group.hasConnectors) throw notFound();
    await queryClient.ensureQueryData(connectorsQuery({ org }));
  },
  component: ConnectorsPage,
  errorComponent: ConnectorsFailure,
});

const HEADER = (
  <PageHeader
    title="Connectors"
    description="Mirror an outside source into the group, with the source's own access"
  />
);

// ConnectorsFailure is the page when it can't tell which connectors there are.
function ConnectorsFailure({ error }: { error: unknown }) {
  const router = useRouter();
  return (
    <>
      {HEADER}
      <PageBody>
        <ReadFailure
          message={failureText(error, UNREACHABLE)}
          onRetry={() => router.invalidate()}
        />
      </PageBody>
    </>
  );
}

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
  const setup = { returnedNotice: { connector, problem }, onNoticeShown };

  return (
    <>
      {HEADER}
      <PageBody>
        {group.can.configureConnectors ? (
          <ConnectorSections
            key={org}
            org={org}
            setup={setup}
            member={memberProps}
          />
        ) : (
          <MemberConnectors key={org} setup={setup} member={memberProps} />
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

// How the setup went that the reader just came back from, as the URL has it.
interface SetupReturn {
  returnedNotice: { connector?: string; problem?: SetupProblem };
  onNoticeShown: () => void;
}

// useSetupNotice is the problem to show for a connector: that of the setup the
// reader just came back from, until they leave the page.
function useSetupNotice({ returnedNotice, onNoticeShown }: SetupReturn) {
  const [notice] = useState(returnedNotice);
  useEffect(() => {
    if (returnedNotice.problem) onNoticeShown();
  }, [returnedNotice.problem, onNoticeShown]);
  return (id: string) => (notice.connector === id ? notice.problem : undefined);
}

interface SectionProps extends MemberProps {
  listed: ListedConnector;
}

// SECTIONS is what each connector shows below its heading (ConnectorSetup).
const SECTIONS: Record<ConnectorId, (props: SectionProps) => ReactNode> = {
  slack: ({ org, listed }) => (
    <SourceConnector org={org} source="slack" listed={listed} />
  ),
  github: ({ org, listed }) => (
    <SourceConnector org={org} source="github" listed={listed} />
  ),
  drive: ({ org, listed }) => (
    <SourceConnector org={org} source="drive" listed={listed} />
  ),
  gong: ({ org, listed }) => <GongConnector org={org} listed={listed} />,
  notion: (props) => <NotionConnector {...props} />,
  salesforce: (props) => <SalesforceConnector {...props} />,
  reference: ({ org, listed }) => (
    <ReferenceConnector org={org} listed={listed} />
  ),
};

const hasSection = (id: string): id is ConnectorId =>
  Object.hasOwn(SECTIONS, id);

// Section is what the page has for a connector. The service may list one that
// is new to this app, or in a state that is: of that only the heading shows.
function Section(props: SectionProps) {
  const { id, status } = props.listed;
  if (!hasSection(id) || !isKnownStatus(status)) return null;
  return <ConnectorBoundary>{SECTIONS[id](props)}</ConnectorBoundary>;
}

// ConnectorSections shows the connectors that can be set up here.
function ConnectorSections({
  org,
  setup,
  member,
}: {
  org: string;
  setup: SetupReturn;
  member: MemberProps;
}) {
  const { data } = useSuspenseQuery(connectorsQuery({ org }));
  const problemOf = useSetupNotice(setup);
  return (
    <div className="flex flex-col gap-12">
      {data.connectors.map((connector) => (
        <div key={connector.id} className="flex flex-col gap-4">
          <ConnectorSetup
            org={org}
            connector={connector}
            problem={problemOf(connector.id)}
          />
          <Section {...member} listed={connector} />
        </div>
      ))}
    </div>
  );
}

// MemberConnectors is what a member who can't configure connectors sees:
// the connectors that read with members' own connections (Notion,
// Salesforce), when they can be set up here. A setup they came back from can
// have been for any connector, so its notice is above them all.
function MemberConnectors({
  setup,
  member,
}: {
  setup: SetupReturn;
  member: MemberProps;
}) {
  const { data } = useSuspenseQuery(connectorsQuery({ org: member.org }));
  const problemOf = useSetupNotice(setup);
  const notices = data.connectors.map(({ id, name }) => {
    const problem = problemOf(id);
    return (
      problem && <SetupNotice key={id} id={id} name={name} problem={problem} />
    );
  });
  const has = (id: ConnectorId) => data.connectors.some((c) => c.id === id);
  if (!has("notion") && !has("salesforce")) {
    return (
      <>
        {notices}
        <EmptyState title="Connectors are managed by admins">
          Your roles don't let you configure this group's connectors.
        </EmptyState>
      </>
    );
  }
  return (
    <div className="flex flex-col gap-12">
      {notices}
      {has("notion") && (
        <ConnectorBoundary>
          <NotionConnector {...member} />
        </ConnectorBoundary>
      )}
      {has("salesforce") && (
        <ConnectorBoundary>
          <SalesforceConnector {...member} />
        </ConnectorBoundary>
      )}
    </div>
  );
}

function ReferenceConnector({
  org,
  listed,
}: {
  org: string;
  listed: ListedConnector;
}) {
  const { data } = useSuspenseQuery(
    sourceConnectorQuery({ org, connector: "reference" }),
  );
  return (
    <section className="flex flex-col gap-6" data-testid="reference-connector">
      {data.status === "running" ? (
        <AddedConnector org={org} listed={listed} view={data} />
      ) : data.status === "unknown" ? (
        // The heading says so already if the list couldn't tell either.
        listed.status !== "unknown" && (
          <p className="text-sm">{STATE_UNREADABLE}</p>
        )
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
  listed,
  view,
}: {
  org: string;
  listed: ListedConnector;
  view: SourceConnectorView;
}) {
  const link = useLinkUsers(org, "reference");

  return (
    <div className="flex flex-col gap-6">
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
        <dt className="text-muted-foreground">Connection</dt>
        <dd className="font-mono">{view.connection}</dd>
        <dt className="text-muted-foreground">Webhook URL</dt>
        <dd className="font-mono break-all" data-testid="connector-webhook-url">
          {listed.webhookUrl}
        </dd>
      </dl>
      <LinkSourceUsers
        org={org}
        users={view.users}
        error={view.usersError}
        identities={view.identities}
        saving={link.isPending}
        onSave={(changes, onSaved) =>
          link.mutate(changes, { onSuccess: onSaved })
        }
      />
    </div>
  );
}
