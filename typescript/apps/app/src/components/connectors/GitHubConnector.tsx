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
  Textarea,
  toast,
} from "internal/components/ui";
import { useForm } from "react-hook-form";
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import { githubConnectorQuery } from "@/lib/queries/connectors";
import {
  linkGitHubIdentities,
  saveGitHubApp,
  type GitHubConnectorView,
} from "@/server/fns/githubConnector";

// The GitHub connector: the admin registers a GitHub App on the
// organization, saves its credentials here (they go to pear), installs it
// on pear's consent page while authorizing the connectors, and links the
// organization's users to members.
export function GitHubConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(githubConnectorQuery({ org }));
  return (
    <section className="flex flex-col gap-6" data-testid="github-connector">
      <div className="flex items-center gap-2">
        <h2 className="text-lg font-medium">GitHub</h2>
        {data.connected ? (
          <Badge data-testid="github-status">Running</Badge>
        ) : (
          <Badge variant="outline" data-testid="github-status">
            Not running
          </Badge>
        )}
      </div>
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
        <dt className="text-muted-foreground">Webhook URL</dt>
        <dd className="font-mono break-all" data-testid="github-webhook-url">
          {data.webhookUrl}
        </dd>
        <dt className="text-muted-foreground">Setup URL</dt>
        <dd className="font-mono break-all" data-testid="github-setup-url">
          {data.setupUrl}
        </dd>
      </dl>
      {data.connected ? (
        <ConnectedGitHub org={org} view={data} />
      ) : (
        <>
          <GitHubAppForm org={org} saved={data.app?.clientId ?? null} />
          {data.app && (
            <p className="text-muted-foreground text-sm">
              Then authorize the connectors above and install the App on your
              organization on Habitat's consent page.
            </p>
          )}
        </>
      )}
    </section>
  );
}

interface AppValues {
  clientId: string;
  slug: string;
  privateKey: string;
  webhookSecret: string;
}

function GitHubAppForm({ org, saved }: { org: string; saved: string | null }) {
  const queryClient = useQueryClient();
  const { register, handleSubmit } = useForm<AppValues>({
    defaultValues: {
      clientId: saved ?? "",
      slug: "",
      privateKey: "",
      webhookSecret: "",
    },
  });
  const save = useMutation({
    mutationFn: (v: AppValues) => saveGitHubApp({ data: { org, ...v } }),
    onSuccess: () => {
      toast.add({ type: "success", title: "GitHub App saved" });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "github", org],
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
        Register a GitHub App on your organization with read access to metadata,
        issues, pull requests and members, the URLs above, and the issues, issue
        comment, pull request, repository, member, membership, team and
        organization events. Then generate a private key and save the App's
        details here.
      </p>
      <Field>
        <FieldLabel htmlFor="github-client-id">Client ID</FieldLabel>
        <Input
          id="github-client-id"
          {...register("clientId", { required: true })}
        />
      </Field>
      <Field>
        <FieldLabel htmlFor="github-slug">App slug</FieldLabel>
        <Input id="github-slug" {...register("slug", { required: true })} />
        <FieldDescription>
          The last part of the App's public page, github.com/apps/&lt;slug&gt;.
        </FieldDescription>
      </Field>
      <Field>
        <FieldLabel htmlFor="github-private-key">Private key</FieldLabel>
        <Textarea
          id="github-private-key"
          autoComplete="off"
          rows={4}
          {...register("privateKey", { required: true })}
        />
      </Field>
      <Field>
        <FieldLabel htmlFor="github-webhook-secret">Webhook secret</FieldLabel>
        <Input
          id="github-webhook-secret"
          type="password"
          autoComplete="off"
          {...register("webhookSecret", { required: true })}
        />
        <FieldDescription>
          The key and secret are kept in Habitat's credential store; the
          connector never sees them.
        </FieldDescription>
      </Field>
      <div>
        <Button
          type="submit"
          variant={saved ? "outline" : "default"}
          disabled={save.isPending}
        >
          Save GitHub App
        </Button>
      </div>
    </form>
  );
}

function ConnectedGitHub({
  org,
  view,
}: {
  org: string;
  view: GitHubConnectorView;
}) {
  const queryClient = useQueryClient();
  const link = useMutation({
    mutationFn: (identities: Record<string, string>) =>
      linkGitHubIdentities({ data: { org, identities } }),
    onSuccess: () => {
      toast.add({
        type: "success",
        title: "Links saved",
        description: "Access updates shortly.",
      });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "github", org],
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
