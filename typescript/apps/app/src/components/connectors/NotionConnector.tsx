import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { Badge, Button, toast } from "internal/components/ui";
import { useEffect, useRef } from "react";
import { notionConnectorQuery } from "@/lib/queries/connectors";
import { groupQuery } from "@/lib/queries/groups";
import { membersQuery } from "@/lib/queries/members";
import {
  setMyNotionShared,
  syncNotionConnector,
  type NotionConnectorView,
} from "@/server/fns/notionConnector";

// What pear's connection page sends back to the connectors page: the
// connection it made (connection, provider), or why it couldn't (error).
export interface ConnectReturn {
  connection?: string;
  provider?: string;
  error?: string;
}

// The Notion connector. An admin starts it by authorizing the connectors
// above; it reads with the members' own Notion connections. Every member
// connects theirs on Habitat's connection page, picking there which Notion
// pages Habitat reaches, and chooses whether the org's connectors may read
// with it. A page is read in Habitat by the members whose shared
// connections reach it.
export function NotionConnector({
  org,
  returned,
  onReturnHandled,
}: {
  org: string;
  returned?: ConnectReturn;
  onReturnHandled?: () => void;
}) {
  const { data } = useSuspenseQuery(notionConnectorQuery({ org }));
  const queryClient = useQueryClient();

  // Back from pear's connection page: say how it went, once, and read the
  // member's connection again.
  const handled = useRef(false);
  useEffect(() => {
    if (!returned || handled.current) return;
    const { connection, provider, error } = returned;
    if (!connection && !error) return;
    if (provider && provider !== "notion.com" && !error) return;
    handled.current = true;
    if (error) {
      toast.add({
        type: "error",
        title: "Couldn't connect Notion",
        description: error,
      });
    } else {
      toast.add({
        type: "success",
        title: "Notion connected",
        description: "Your Notion connection is ready.",
      });
    }
    void queryClient.invalidateQueries({
      queryKey: ["connectors", "notion", org],
    });
    onReturnHandled?.();
  }, [returned, org, queryClient, onReturnHandled]);

  return (
    <section className="flex flex-col gap-6" data-testid="notion-connector">
      <div className="flex items-center gap-2">
        <h2 className="text-lg font-medium">Notion</h2>
        {data.connected ? (
          <Badge data-testid="notion-status">Running</Badge>
        ) : (
          <Badge variant="outline" data-testid="notion-status">
            Not running
          </Badge>
        )}
      </div>
      {!data.connected && (
        <p
          className="text-muted-foreground text-sm"
          data-testid="notion-next-step"
        >
          {data.canSync
            ? "Authorize the connectors above to start the Notion connector."
            : "An admin starts the Notion connector."}{" "}
          It reads with the Notion connections members share.
        </p>
      )}
      <MyNotion org={org} view={data} />
      {data.connected && <SharedMembers org={org} view={data} />}
      {data.connected && data.canSync && <SyncNotion org={org} />}
    </section>
  );
}

function MyNotion({ org, view }: { org: string; view: NotionConnectorView }) {
  const queryClient = useQueryClient();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));
  const orgName = group.name ?? "the group";
  const share = useMutation({
    mutationFn: (shared: boolean) =>
      setMyNotionShared({
        data: { org, id: view.myConnection!.id, shared },
      }),
    onSuccess: ({ shared }) => {
      toast.add({
        type: "success",
        title: shared ? "Shared" : "Stopped sharing",
        description: shared
          ? "The connector reads with your Notion at its next sync."
          : "The connector no longer reads with your Notion.",
      });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "notion", org],
      });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't change sharing",
        description: e.message,
      }),
  });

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
      <label className="flex items-center gap-2 text-sm">
        <input
          type="checkbox"
          data-testid="notion-shared"
          checked={mine.shared}
          disabled={share.isPending}
          onChange={(e) => share.mutate(e.target.checked)}
        />
        Share with {orgName}'s connectors
      </label>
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
      {view.sharedMembersError ? (
        <p className="text-destructive text-sm">{view.sharedMembersError}</p>
      ) : view.sharedMembers.length === 0 ? (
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

function SyncNotion({ org }: { org: string }) {
  const sync = useMutation({
    mutationFn: () => syncNotionConnector({ data: { org } }),
    onSuccess: () =>
      toast.add({
        type: "success",
        title: "Syncing",
        description: "Changes in Notion show up shortly.",
      }),
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't sync",
        description: e.message,
      }),
  });
  return (
    <div>
      <Button
        variant="outline"
        onClick={() => sync.mutate()}
        disabled={sync.isPending}
      >
        Sync now
      </Button>
    </div>
  );
}
