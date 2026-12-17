import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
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
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import { slackConnectorQuery } from "@/lib/queries/connectors";
import {
  linkSlackIdentities,
  saveSlackApp,
  startSlackConnection,
  type SlackConnectorView,
} from "@/server/fns/slackConnector";

// The Slack connector: the admin creates an internal Slack app for the
// workspace, saves its credentials here (they go to pear), installs it, and
// links the workspace's users to members.
export function SlackConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(slackConnectorQuery({ org }));
  return (
    <section className="flex flex-col gap-6" data-testid="slack-connector">
      <div className="flex items-center gap-2">
        <h2 className="text-lg font-medium">Slack</h2>
        {data.connected ? (
          <Badge data-testid="slack-status">Connected</Badge>
        ) : (
          <Badge variant="outline" data-testid="slack-status">
            Not connected
          </Badge>
        )}
      </div>
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
        <dt className="text-muted-foreground">Events Request URL</dt>
        <dd className="font-mono break-all" data-testid="slack-request-url">
          {data.requestUrl}
        </dd>
        <dt className="text-muted-foreground">OAuth redirect URL</dt>
        <dd className="font-mono break-all" data-testid="slack-redirect-url">
          {data.redirectUrl}
        </dd>
      </dl>
      {data.connected ? (
        <ConnectedSlack org={org} view={data} />
      ) : (
        <>
          <SlackAppForm org={org} saved={data.app?.clientId ?? null} />
          {data.app && <ConnectSlack org={org} />}
        </>
      )}
    </section>
  );
}

interface AppValues {
  clientId: string;
  clientSecret: string;
  signingSecret: string;
}

function SlackAppForm({ org, saved }: { org: string; saved: string | null }) {
  const queryClient = useQueryClient();
  const { register, handleSubmit } = useForm<AppValues>({
    defaultValues: {
      clientId: saved ?? "",
      clientSecret: "",
      signingSecret: "",
    },
  });
  const save = useMutation({
    mutationFn: (v: AppValues) => saveSlackApp({ data: { org, ...v } }),
    onSuccess: () => {
      toast.add({ type: "success", title: "Slack app saved" });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "slack", org],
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
      onSubmit={handleSubmit((v) => save.mutate(v))}
    >
      <p className="text-muted-foreground text-sm">
        Create an app for your workspace at api.slack.com with the bot scopes
        channels:read, channels:history, groups:read, groups:history, users:read
        and users:read.email, the URLs above, and the message, member and
        channel events. Then save its credentials here.
      </p>
      <Field>
        <FieldLabel htmlFor="slack-client-id">Client ID</FieldLabel>
        <Input
          id="slack-client-id"
          {...register("clientId", { required: true })}
        />
      </Field>
      <Field>
        <FieldLabel htmlFor="slack-client-secret">Client secret</FieldLabel>
        <Input
          id="slack-client-secret"
          type="password"
          autoComplete="off"
          {...register("clientSecret", { required: true })}
        />
      </Field>
      <Field>
        <FieldLabel htmlFor="slack-signing-secret">Signing secret</FieldLabel>
        <Input
          id="slack-signing-secret"
          type="password"
          autoComplete="off"
          {...register("signingSecret", { required: true })}
        />
        <FieldDescription>
          The secrets are kept in Habitat's credential store; the connector
          never sees them.
        </FieldDescription>
      </Field>
      <div>
        <Button
          type="submit"
          variant={saved ? "outline" : "default"}
          disabled={save.isPending}
        >
          Save Slack app
        </Button>
      </div>
    </form>
  );
}

function ConnectSlack({ org }: { org: string }) {
  const start = useMutation({
    mutationFn: () => startSlackConnection({ data: { org } }),
    onSuccess: ({ authorizationUrl }) =>
      window.location.assign(authorizationUrl),
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't connect",
        description: e.message,
      }),
  });
  return (
    <div>
      <Button onClick={() => start.mutate()} disabled={start.isPending}>
        Connect Slack
      </Button>
    </div>
  );
}

function ConnectedSlack({
  org,
  view,
}: {
  org: string;
  view: SlackConnectorView;
}) {
  const queryClient = useQueryClient();
  const link = useMutation({
    mutationFn: (identities: Record<string, string>) =>
      linkSlackIdentities({ data: { org, identities } }),
    onSuccess: () => {
      toast.add({
        type: "success",
        title: "Links saved",
        description: "Access updates shortly.",
      });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "slack", org],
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
