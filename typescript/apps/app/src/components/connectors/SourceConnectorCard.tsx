import { useMutation, useQueryClient } from "@tanstack/react-query";
import { toast } from "internal/components/ui";
import type { ReactNode } from "react";
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import type { SourceConnectorView } from "@/server/fns/connectorShared";

export interface SourceConnectorLabels {
  // Shown while the connector isn't running.
  nextStep: { available: string; unavailable: string };
  // For a source with webhooks: its own app's webhook URL (label, then
  // ", for your own <app>"), and what to say when Habitat's app delivers.
  webhook?: {
    label: string;
    app: string;
    urlTestId: string;
    shared: string;
  };
}

// SourceConnectorCard is what a source connector shows below its heading
// (ConnectorSetup): how the source's events reach it, and the linking of the
// source's users to members. actions show once it runs, above the users.
export function SourceConnectorCard({
  source,
  org,
  labels,
  view,
  onLink,
  actions,
}: {
  source: "slack" | "github" | "drive" | "gong";
  org: string;
  labels: SourceConnectorLabels;
  view: SourceConnectorView;
  onLink: (identities: Record<string, string>) => Promise<unknown>;
  actions?: ReactNode;
}) {
  const queryClient = useQueryClient();
  const link = useMutation({
    mutationFn: onLink,
    onSuccess: () => {
      toast.add({
        type: "success",
        title: "Links saved",
        description: "Access updates shortly.",
      });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", source, org],
      });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't save",
        description: e.message,
      }),
  });
  const { webhook } = labels;
  return (
    <section
      className="flex flex-col gap-6"
      data-testid={`${source}-connector`}
    >
      {webhook && (
        <dl className="grid gap-x-4 gap-y-2 sm:grid-cols-[max-content_1fr] text-sm">
          {view.sharedApp ? (
            <>
              <dt className="text-muted-foreground">Events</dt>
              <dd data-testid={`${source}-shared-app`}>{webhook.shared}</dd>
            </>
          ) : (
            <>
              <dt className="text-muted-foreground">
                {webhook.label}, for your own {webhook.app}
              </dt>
              <dd
                className="font-mono break-all"
                data-testid={webhook.urlTestId}
              >
                {view.webhookUrl}
              </dd>
            </>
          )}
        </dl>
      )}
      {view.connected ? (
        <>
          {actions}
          <LinkSourceUsers
            org={org}
            users={view.users}
            error={view.usersError}
            identities={view.identities}
            saving={link.isPending}
            onSave={(identities) => link.mutate(identities)}
          />
        </>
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
