import { useMutation, useQueryClient } from "@tanstack/react-query";
import { toast } from "internal/components/ui";
import type { ReactNode } from "react";
import {
  type LinkChanges,
  LinkSourceUsers,
} from "@/components/connectors/LinkSourceUsers";
import { ReadFailure } from "@/components/connectors/ReadFailure";
import {
  type ListedConnector,
  type SourceId,
  STATE_UNREADABLE,
} from "@/lib/connectors";
import type { SourceConnectorView } from "@/server/connectorViews";
import { linkConnectorUsers } from "@/server/fns/connectors";

export interface SourceConnectorLabels {
  // Shown while the connector isn't running.
  nextStep: { available: string; unavailable: string };
  // For a source with webhooks: what to say when Habitat's app delivers them,
  // and, where an org can have its own app, that app's webhook URL (label,
  // then ", for your own <app>").
  webhook?: {
    shared: string;
    own?: { label: string; app: string; urlTestId: string };
  };
}

// useLinkUsers saves changes to which of a source's users are which members.
export function useLinkUsers(org: string, source: SourceId) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (changes: LinkChanges) =>
      linkConnectorUsers({ data: { org, connector: source, changes } }),
    onSuccess: () => {
      toast.add({
        type: "success",
        title: "Links saved",
        description: "Access updates shortly.",
      });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't save",
        description: e.message,
      }),
    // Also after a failure: some of the changes may be saved.
    onSettled: () =>
      void queryClient.invalidateQueries({
        queryKey: ["connectors", source, org],
      }),
  });
}

// SourceConnectorCard is what a source connector shows below its heading
// (ConnectorSetup): how the source's events reach it, and the linking of the
// source's users to members. actions show once it runs, above the users.
export function SourceConnectorCard({
  source,
  org,
  labels,
  listed,
  view,
  actions,
}: {
  source: Exclude<SourceId, "reference">;
  org: string;
  labels: SourceConnectorLabels;
  listed: ListedConnector;
  view: SourceConnectorView;
  actions?: ReactNode;
}) {
  const queryClient = useQueryClient();
  const link = useLinkUsers(org, source);
  const { webhook } = labels;
  const ownWebhook = listed.webhookUrl ? webhook?.own : undefined;
  return (
    <section
      className="flex flex-col gap-6"
      data-testid={`${source}-connector`}
    >
      {webhook && view.sharedApp ? (
        <dl className="grid gap-x-4 gap-y-2 sm:grid-cols-[max-content_1fr] text-sm">
          <dt className="text-muted-foreground">Events</dt>
          <dd data-testid={`${source}-shared-app`}>{webhook.shared}</dd>
        </dl>
      ) : (
        ownWebhook && (
          <dl className="grid gap-x-4 gap-y-2 sm:grid-cols-[max-content_1fr] text-sm">
            <dt className="text-muted-foreground">
              {ownWebhook.label}, for your own {ownWebhook.app}
            </dt>
            <dd
              className="font-mono break-all"
              data-testid={ownWebhook.urlTestId}
            >
              {listed.webhookUrl}
            </dd>
          </dl>
        )
      )}
      {view.status === "running" ? (
        <>
          {actions}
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
        </>
      ) : view.status === "unknown" ? (
        // The heading says so already if the list couldn't tell either.
        listed.status !== "unknown" && (
          <ReadFailure
            message={STATE_UNREADABLE}
            onRetry={() =>
              queryClient.invalidateQueries({ queryKey: ["connectors"] })
            }
          />
        )
      ) : (
        <p
          className="text-muted-foreground text-sm"
          data-testid={`${source}-next-step`}
        >
          {view.available
            ? labels.nextStep.available
            : labels.nextStep.unavailable}
        </p>
      )}
    </section>
  );
}
