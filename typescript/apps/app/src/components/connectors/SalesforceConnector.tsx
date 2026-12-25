import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import {
  Badge,
  Button,
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  toast,
} from "internal/components/ui";
import { useState, type ReactNode } from "react";
import { ShareConnection } from "@/components/connectors/ShareConnection";
import { useConnectReturn } from "@/components/connectors/useConnectReturn";
import type { ConnectReturn } from "@/lib/connectReturn";
import {
  defaultsRefused,
  objectsChange,
  orgChange,
  orgLabel,
  ownLine,
  PICK_ORG,
  takesLine,
  type BegunChoice,
} from "@/lib/salesforceConnector";
import { salesforceConnectorQuery } from "@/lib/queries/connectors";
import { membersQuery } from "@/lib/queries/members";
import type {
  SalesforceAdminView,
  SalesforceConnectorView,
} from "@/server/connectors/salesforce";
import {
  setMySalesforceShared,
  setSalesforceObjects,
  setSalesforceOrg,
  syncSalesforceConnector,
} from "@/server/fns/salesforceConnector";

// The Salesforce connector. An admin starts it by setting it up
// above, then picks the Salesforce org and the objects to mirror.
// Like Notion's it reads with the members' own connections: every member
// connects theirs on Habitat's connection page, and reads in Habitat what
// Salesforce shows them. The server sends the lists only to admins.
export function SalesforceConnector({
  org,
  returned,
  onReturnHandled,
}: {
  org: string;
  returned?: ConnectReturn;
  onReturnHandled?: () => void;
}) {
  const { data } = useSuspenseQuery(salesforceConnectorQuery({ org }));
  useConnectReturn({
    org,
    source: "salesforce",
    provider: "salesforce.com",
    name: "Salesforce",
    returned,
    onReturnHandled,
  });
  const { admin } = data;
  const [picks, setPicks] = useState(0);
  return (
    <section className="flex flex-col gap-6" data-testid="salesforce-connector">
      {/* Whoever sets connectors up has ConnectorSetup's heading. */}
      {!data.canConfigure && (
        <div className="flex items-center gap-2">
          <h2 className="text-lg font-medium">Salesforce</h2>
          {!data.error && (
            <Badge
              variant={data.connected ? "default" : "outline"}
              data-testid="salesforce-status"
            >
              {data.connected ? "Running" : "Not running"}
            </Badge>
          )}
        </div>
      )}
      {data.error && (
        <p className="text-destructive text-sm" data-testid="salesforce-error">
          {data.error}
        </p>
      )}
      {!data.connected && !data.error && (
        <p
          className="text-muted-foreground text-sm"
          data-testid="salesforce-next-step"
        >
          {data.canConfigure
            ? "Set up Salesforce above to start the connector."
            : "An admin starts the Salesforce connector."}{" "}
          It reads with the Salesforce connections members share.
        </p>
      )}
      {admin && admin.progress.length > 0 && (
        <div className="flex flex-col gap-4">
          <ul
            className="flex flex-col gap-1 text-sm"
            data-testid="salesforce-progress"
          >
            {admin.progress.map((line) => (
              <li key={line}>{line}</li>
            ))}
          </ul>
          {admin.objects.some((o) => o.chosen) && <SyncNow org={org} />}
        </div>
      )}
      <MySalesforce org={org} view={data} />
      {admin && (
        <>
          <MirroredOrg
            org={org}
            view={admin}
            onPicked={() => setPicks((n) => n + 1)}
          />
          {admin.org !== null && (
            // Begins anew when another org is picked here, but not when
            // another admin picked one: why a save was refused still shows.
            <MirroredObjects
              key={picks}
              org={org}
              view={{ org: admin.org, objects: admin.objects }}
            />
          )}
          <SalesforceMembers org={org} members={admin.members} />
        </>
      )}
    </section>
  );
}

function MySalesforce({
  org,
  view,
}: {
  org: string;
  view: SalesforceConnectorView;
}) {
  const { myConnections: mine, own } = view;
  const isShared = mine.some((c) => c.shared && c.status === "active");
  return (
    <div className="flex flex-col gap-3">
      <h3 className="font-medium">Your Salesforce</h3>
      {view.myConnectionsError && (
        <p
          className="text-destructive text-sm"
          data-testid="salesforce-my-error"
        >
          {view.myConnectionsError}
        </p>
      )}
      {mine.length === 0 && !view.myConnectionsError && (
        <p className="text-muted-foreground text-sm">
          Connect your Salesforce to read in Habitat the records and fields that
          Salesforce shows you.
        </p>
      )}
      {isShared && own && (
        <p
          className="text-sm"
          data-testid="salesforce-own"
          data-state={own.state}
        >
          {ownLine(own, view.isLoading)}
        </p>
      )}
      {mine.map((c) => (
        <div key={c.id} className="flex flex-col gap-1">
          <p className="text-sm">
            <span className="font-medium" data-testid="salesforce-account">
              {c.account ?? c.id}
            </span>
            {c.status !== "active" && (
              <span className="text-muted-foreground">
                {" "}
                ({c.status === "revoked" ? "ended" : "needs a new sign-in"})
              </span>
            )}
          </p>
          <ShareConnection
            org={org}
            source="salesforce"
            name="Salesforce"
            shared={c.shared}
            onShare={(shared) =>
              setMySalesforceShared({ data: { org, id: c.id, shared } })
            }
          />
        </div>
      ))}
      {view.available ? (
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            render={
              <a href={view.connectUrl} data-testid="salesforce-connect" />
            }
          >
            {mine.length === 0
              ? "Connect Salesforce"
              : "Connect another Salesforce"}
          </Button>
          <Button
            variant="link"
            render={
              <a
                href={view.connectSandboxUrl}
                data-testid="salesforce-connect-sandbox"
              />
            }
          >
            Connect a sandbox
          </Button>
        </div>
      ) : (
        <p className="text-muted-foreground text-sm">
          Habitat has no Salesforce OAuth client for this organization yet.
        </p>
      )}
    </div>
  );
}

// ConfirmRemoval asks before records are removed from Habitat.
function ConfirmRemoval({
  open,
  onOpenChange,
  title,
  action,
  onConfirm,
  children,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  action: string;
  onConfirm: () => void;
  children: ReactNode;
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent data-testid="salesforce-confirm">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{children}</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>
            Cancel
          </DialogClose>
          <Button
            variant="destructive"
            onClick={() => {
              onOpenChange(false);
              onConfirm();
            }}
          >
            {action}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// Refused says why a choice was not saved, where it was made.
function Refused({ error }: { error: Error | null }) {
  if (!error) return null;
  return (
    <p
      role="alert"
      className="text-destructive text-sm"
      data-testid="salesforce-refused"
    >
      Not saved. {error.message}
    </p>
  );
}

function MirroredOrg({
  org,
  view,
  onPicked,
}: {
  org: string;
  view: SalesforceAdminView;
  onPicked: () => void;
}) {
  const queryClient = useQueryClient();
  const [picked, setPicked] = useState<string>();
  const [asking, setAsking] = useState(false);
  const save = useMutation({
    mutationFn: async (data: { id: string; replaces: string | null }) => {
      const { refused } = await setSalesforceOrg({ data: { org, ...data } });
      return { org: data.id, refused };
    },
    onSuccess: () => {
      setPicked(undefined);
      onPicked();
    },
    // Also after a refusal: that may be as the page is old.
    onSettled: () =>
      queryClient.invalidateQueries({
        queryKey: ["connectors", "salesforce", org],
      }),
  });
  const current = view.orgs.find((o) => o.id === view.org);
  const change = orgChange(view, picked);
  const next = change?.next;
  const refused = defaultsRefused(save.data, view);
  return (
    <div className="flex flex-col gap-3" data-testid="salesforce-org">
      <h3 className="font-medium">Salesforce organization</h3>
      {view.org === null && <p className="text-sm">{PICK_ORG}</p>}
      {view.org === null && view.orgs.length === 0 && (
        <p className="text-muted-foreground text-sm">
          The organizations of members who share their Salesforce show up here,
          a few minutes after the first one does. Connect yours to start.
        </p>
      )}
      {view.org !== null && !current && (
        <p className="text-sm">
          When Habitat last looked, there was no connection it can use to the
          organization mirrored here.
        </p>
      )}
      <ul className="flex flex-col gap-1 text-sm">
        {view.orgs.map((o) => (
          <li key={o.id}>
            <label className="flex items-center gap-2">
              <input
                type="radio"
                name="salesforce-org"
                value={o.id}
                checked={o.id === (picked ?? view.org)}
                disabled={save.isPending}
                onChange={() => {
                  save.reset();
                  setPicked(o.id);
                }}
              />
              <span className="font-medium">{o.name}</span>
              {o.sandbox && <Badge variant="outline">Sandbox</Badge>}
              <span className="text-muted-foreground">
                {o.members} {o.members === 1 ? "member" : "members"}
              </span>
            </label>
          </li>
        ))}
      </ul>
      <Refused error={save.error} />
      {refused && (
        <p
          role="alert"
          className="text-destructive text-sm"
          data-testid="salesforce-defaults-refused"
        >
          {refused}
        </p>
      )}
      {(change || save.isPending) && (
        <div>
          <Button
            disabled={save.isPending}
            onClick={() =>
              change!.asks ? setAsking(true) : save.mutate(change!.send)
            }
          >
            {save.isPending ? "Counting records…" : "Mirror this organization"}
          </Button>
        </div>
      )}
      <ConfirmRemoval
        open={asking && !!next}
        onOpenChange={setAsking}
        title={`Mirror ${next && orgLabel(next)} instead?`}
        action="Remove and mirror"
        onConfirm={() => change && save.mutate(change.send)}
      >
        All records of{" "}
        {current ? orgLabel(current) : "the organization mirrored now"} will be
        removed from Habitat, and the records of {next && orgLabel(next)}{" "}
        loaded. Nothing changes in Salesforce.
      </ConfirmRemoval>
    </div>
  );
}

function MirroredObjects({
  org,
  view,
}: {
  org: string;
  view: { org: string; objects: SalesforceAdminView["objects"] };
}) {
  const queryClient = useQueryClient();
  const [search, setSearch] = useState("");
  const [begun, setBegun] = useState<BegunChoice>();
  const [asking, setAsking] = useState(false);
  const { chosen, removed, isChanged, asks, send } = objectsChange(view, begun);
  const isOn = new Set(send.objects);
  const reload = () =>
    queryClient.invalidateQueries({
      queryKey: ["connectors", "salesforce", org],
    });
  const save = useMutation({
    mutationFn: async () => {
      const { hours } = await setSalesforceObjects({ data: { org, ...send } });
      return { org: send.mirrored, hours };
    },
    onSuccess: async () => {
      // First, or the boxes would show the last choice for a moment.
      await reload();
      setBegun(undefined);
    },
    // That may be as the page is old. What was ticked stays, on top of it.
    onError: reload,
  });
  const wanted = search.trim().toLowerCase();
  const found = view.objects.filter(
    (o) =>
      o.label.toLowerCase().includes(wanted) ||
      o.name.toLowerCase().includes(wanted),
  );
  const takes = takesLine(save.data, view.org);
  return (
    <div className="flex flex-col gap-3" data-testid="salesforce-objects">
      <h3 className="font-medium">Objects to mirror</h3>
      <Input
        type="search"
        className="max-w-sm"
        placeholder="Search objects"
        aria-label="Search objects"
        value={search}
        onChange={(e) => setSearch(e.target.value)}
      />
      <ul className="flex max-h-80 max-w-xl flex-col gap-1 overflow-y-auto rounded-md border p-3 text-sm">
        {found.map((o) => (
          <li key={o.name}>
            <label className="flex items-center gap-2">
              <input
                type="checkbox"
                value={o.name}
                checked={isOn.has(o.name)}
                disabled={save.isPending}
                onChange={(e) => {
                  const on = e.target.checked;
                  save.reset();
                  setBegun((b) => ({
                    org: view.org,
                    on: { ...(b?.org === view.org && b.on), [o.name]: on },
                  }));
                }}
              />
              <span>{o.label}</span>
              {o.label !== o.name && (
                <span className="text-muted-foreground">{o.name}</span>
              )}
              {o.custom && <Badge variant="outline">Custom</Badge>}
            </label>
          </li>
        ))}
        {found.length === 0 && (
          <li className="text-muted-foreground">No object matches.</li>
        )}
      </ul>
      {view.objects.every((o) => o.standard) && (
        <p className="text-muted-foreground text-sm">
          More objects show up here once Habitat has read which ones your
          Salesforce has.
        </p>
      )}
      <Refused error={save.error} />
      {takes && (
        <p className="text-sm" data-testid="salesforce-takes">
          {takes}
        </p>
      )}
      <div className="flex items-center gap-3">
        <Button
          disabled={!isChanged || save.isPending}
          onClick={() => (asks ? setAsking(true) : save.mutate())}
        >
          {save.isPending ? "Counting records…" : "Save objects"}
        </Button>
        <span className="text-muted-foreground text-sm">
          {chosen.length} chosen
        </span>
      </div>
      <ConfirmRemoval
        open={asking}
        onOpenChange={setAsking}
        title={
          removed.length === 1
            ? `Stop mirroring ${removed[0]!.label}?`
            : `Stop mirroring ${removed.length} objects?`
        }
        action="Remove and save"
        onConfirm={() => save.mutate()}
      >
        All records of {removed.map((o) => o.label).join(", ")} will be removed
        from Habitat. Nothing changes in Salesforce.
      </ConfirmRemoval>
    </div>
  );
}

function SalesforceMembers({
  org,
  members: shared,
}: {
  org: string;
  members: SalesforceAdminView["members"];
}) {
  const { data: members } = useSuspenseQuery(membersQuery({ org }));
  const nameOf = (did: string) =>
    members.find((m) => m.did === did)?.handle ?? did;
  return (
    <div className="flex flex-col gap-2">
      <h3 className="font-medium">Members who shared</h3>
      {shared.length === 0 ? (
        <p
          className="text-muted-foreground text-sm"
          data-testid="salesforce-shared-members"
        >
          No one has shared their Salesforce yet.
        </p>
      ) : (
        <ul
          className="flex flex-col gap-1 text-sm"
          data-testid="salesforce-shared-members"
        >
          {shared.map((m, i) => (
            // A member may have shared several.
            <li
              key={`${m.did} ${i}`}
              className="flex flex-wrap items-center gap-2"
            >
              <span className="font-medium">{nameOf(m.did)}</span>
              {m.user && (
                <span className="text-muted-foreground">({m.user})</span>
              )}
              <Badge variant={m.label === "Reading" ? "secondary" : "outline"}>
                {m.label}
              </Badge>
              {m.failing && (
                <span className="text-muted-foreground w-full">
                  {m.failing}
                </span>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function SyncNow({ org }: { org: string }) {
  const sync = useMutation({
    mutationFn: () => syncSalesforceConnector({ data: { org } }),
    onSuccess: ({ waits }) =>
      toast.add(
        waits
          ? { type: "info", title: "The sync has to wait", description: waits }
          : {
              type: "success",
              title: "Syncing",
              description: "Changes in Salesforce show up shortly.",
            },
      ),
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
