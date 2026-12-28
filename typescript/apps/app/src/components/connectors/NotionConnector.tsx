import { useSuspenseQuery } from "@tanstack/react-query";
import { Badge, Button } from "internal/components/ui";
import { ShareConnection } from "@/components/connectors/ShareConnection";
import { SyncNow } from "@/components/connectors/SyncNow";
import { useConnectReturn } from "@/components/connectors/useConnectReturn";
import type { ListedConnector } from "@/lib/connectors";
import type { ConnectReturn } from "@/lib/connectReturn";
import { notionConnectorQuery } from "@/lib/queries/connectors";
import { membersQuery } from "@/lib/queries/members";
import type { NotionConnectorView } from "@/server/connectorViews";

// The Notion connector. An admin starts it by setting it up above;
// it reads with the members' own Notion connections. Every member connects
// theirs on Habitat's connection page, picking there which Notion pages
// Habitat reaches, and chooses whether the org's connectors may read with it.
// A page is read in Habitat by the members whose shared connections reach it.
export function NotionConnector({
  org,
  listed,
  returned,
  onReturnHandled,
}: {
  org: string;
  // For whoever has ConnectorSetup's heading, which says of what it is given
  // here that its state is unknown.
  listed?: ListedConnector;
  returned?: ConnectReturn;
  onReturnHandled?: () => void;
}) {
  const { data } = useSuspenseQuery(notionConnectorQuery({ org }));
  useConnectReturn({
    org,
    source: "notion",
    name: "Notion",
    returned,
    onReturnHandled,
  });

  return (
    <section className="flex flex-col gap-6" data-testid="notion-connector">
      {/* Whoever sets connectors up has ConnectorSetup's heading. */}
      {!data.canSync && (
        <div className="flex items-center gap-2">
          <h2 className="text-lg font-medium">Notion</h2>
          {!data.error && (
            <Badge
              variant={data.connected ? "default" : "outline"}
              data-testid="notion-status"
            >
              {data.connected ? "Running" : "Not running"}
            </Badge>
          )}
        </div>
      )}
      {data.error && listed?.status !== "unknown" && (
        <p className="text-destructive text-sm" data-testid="notion-error">
          {data.error}
        </p>
      )}
      {!data.connected && !data.error && (
        <p
          className="text-muted-foreground text-sm"
          data-testid="notion-next-step"
        >
          {data.canSync
            ? "Set up Notion above to start the connector."
            : "An admin starts the Notion connector."}{" "}
          It reads with the Notion connections members share.
        </p>
      )}
      <MyNotion org={org} view={data} />
      {data.connected && <SharedMembers org={org} view={data} />}
      {data.connected && data.canSync && (
        <SyncNow
          org={org}
          connector="notion"
          done="Changes in Notion show up shortly."
        />
      )}
    </section>
  );
}

function MyNotion({ org, view }: { org: string; view: NotionConnectorView }) {
  if (view.myConnectionError) {
    return (
      <p className="text-destructive text-sm" data-testid="notion-my-error">
        {view.myConnectionError}
      </p>
    );
  }
  const mine = view.myConnection;
  if (!mine) {
    return (
      <div className="flex flex-col gap-2">
        <h3 className="font-medium">Your Notion</h3>
        {view.available ? (
          <>
            <p className="text-muted-foreground text-sm">
              Connect your Notion and pick the pages Habitat may read. The pages
              you pick are read in Habitat by you and by the other members whose
              own Notion reaches them.
            </p>
            <div>
              <Button
                variant="outline"
                render={
                  <a href={view.connectUrl} data-testid="notion-connect" />
                }
              >
                Connect your Notion
              </Button>
            </div>
          </>
        ) : (
          <p className="text-muted-foreground text-sm">
            Habitat has no Notion OAuth client for this organization yet.
          </p>
        )}
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-2">
      <h3 className="font-medium">Your Notion</h3>
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
        <dt className="text-muted-foreground">Account</dt>
        <dd data-testid="notion-account">{mine.account ?? mine.id}</dd>
        {mine.status !== "active" && (
          <>
            <dt className="text-muted-foreground">Status</dt>
            <dd>{mine.status}</dd>
          </>
        )}
      </dl>
      <ShareConnection
        org={org}
        source="notion"
        name="Notion"
        id={mine.id}
        shared={mine.shared}
      />
    </div>
  );
}

function SharedMembers({
  org,
  view,
}: {
  org: string;
  view: NotionConnectorView;
}) {
  const { data: members } = useSuspenseQuery(membersQuery({ org }));
  const nameOf = (did: string) =>
    members.find((m) => m.did === did)?.handle ?? did;
  return (
    <div className="flex flex-col gap-2">
      <h3 className="font-medium">Members who shared</h3>
      {view.sharedMembers.length === 0 ? (
        <p
          className="text-muted-foreground text-sm"
          data-testid="notion-shared-members"
        >
          No one has shared their Notion yet.
        </p>
      ) : (
        <ul
          className="flex flex-col gap-1 text-sm"
          data-testid="notion-shared-members"
        >
          {view.sharedMembers.map((m) => (
            <li key={m.did}>
              <span className="font-medium">{nameOf(m.did)}</span>
              {m.account && (
                <span className="text-muted-foreground"> ({m.account})</span>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
