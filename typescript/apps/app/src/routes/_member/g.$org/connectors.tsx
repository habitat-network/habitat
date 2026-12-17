import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import {
  Badge,
  Button,
  Field,
  FieldDescription,
  FieldLabel,
  Input,
  toast,
} from "internal/components/ui";
import { useForm } from "react-hook-form";
import {
  EmptyState,
  PageBody,
  PageHeader,
} from "@/components/shell/PageHeader";
import { referenceConnectorQuery } from "@/lib/queries/connectors";
import { groupQuery } from "@/lib/queries/groups";
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import { SlackConnector } from "@/components/connectors/SlackConnector";
import {
  addReferenceConnector,
  linkReferenceIdentities,
  type ReferenceConnectorView,
} from "@/server/fns/connectors";

// Connectors: outside sources mirrored into the group's spaces, with the
// source's own access: Slack, and the reference connector over the fake
// chat source. The page is dev-only while connectors are in development. An admin adds it with the
// source's API key and webhook secret, which go to pear's credential store,
// and then links the source's users to members.

export const Route = createFileRoute("/_member/g/$org/connectors")({
  loader: ({ context, params }) =>
    context.queryClient.ensureQueryData(groupQuery({ org: params.org })),
  component: ConnectorsPage,
});

function ConnectorsPage() {
  const { org } = Route.useParams();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));

  return (
    <>
      <PageHeader
        title="Connectors"
        description="Mirror an outside source into the group, with the source's own access"
      />
      <PageBody>
        {group.can.configureConnectors ? (
          <div className="flex flex-col gap-12">
            <SlackConnector org={org} />
            <ReferenceConnector org={org} />
          </div>
        ) : (
          <EmptyState title="Connectors are managed by admins">
            Your roles don't let you configure this group's connectors.
          </EmptyState>
        )}
      </PageBody>
    </>
  );
}

function ReferenceConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(referenceConnectorQuery({ org }));
  return (
    <section className="flex flex-col gap-6" data-testid="reference-connector">
      <div className="flex items-center gap-2">
        <h2 className="text-lg font-medium">Reference chat</h2>
        {data.added ? (
          <Badge data-testid="connector-status">Added</Badge>
        ) : (
          <Badge variant="outline" data-testid="connector-status">
            Not added
          </Badge>
        )}
      </div>
      {data.added ? (
        <AddedConnector org={org} view={data} />
      ) : (
        <AddConnectorForm org={org} />
      )}
    </section>
  );
}

interface AddValues {
  host: string;
  apiKey: string;
  webhookSecret: string;
}

function AddConnectorForm({ org }: { org: string }) {
  const queryClient = useQueryClient();
  const { register, handleSubmit } = useForm<AddValues>({
    defaultValues: { host: "", apiKey: "", webhookSecret: "" },
  });
  const add = useMutation({
    mutationFn: (v: AddValues) =>
      addReferenceConnector({ data: { org, ...v } }),
    onSuccess: () => {
      toast.add({
        type: "success",
        title: "Connector added",
        description: "Its first sync has started.",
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
    <form
      className="flex max-w-lg flex-col gap-4"
      onSubmit={handleSubmit((v) => add.mutate(v))}
    >
      <Field>
        <FieldLabel htmlFor="connector-host">Source host</FieldLabel>
        <Input
          id="connector-host"
          placeholder="chat.example.com"
          {...register("host", { required: true })}
        />
        <FieldDescription>
          The source's API host, without https://.
        </FieldDescription>
      </Field>
      <Field>
        <FieldLabel htmlFor="connector-api-key">API key</FieldLabel>
        <Input
          id="connector-api-key"
          type="password"
          autoComplete="off"
          {...register("apiKey", { required: true })}
        />
      </Field>
      <Field>
        <FieldLabel htmlFor="connector-webhook-secret">
          Webhook secret
        </FieldLabel>
        <Input
          id="connector-webhook-secret"
          type="password"
          autoComplete="off"
          {...register("webhookSecret", { required: true })}
        />
        <FieldDescription>
          Both secrets are kept in Habitat's credential store; the connector
          never sees them.
        </FieldDescription>
      </Field>
      <div>
        <Button type="submit" disabled={add.isPending}>
          Add connector
        </Button>
      </div>
    </form>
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
