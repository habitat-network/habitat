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
import { driveConnectorQuery } from "@/lib/queries/connectors";
import {
  linkDriveIdentities,
  saveDriveClient,
  syncDriveConnector,
  type DriveConnectorView,
} from "@/server/fns/driveConnector";

// The Google Drive connector: the admin creates an internal OAuth client
// in the org's Google Cloud project, saves it here (its secret goes to
// pear), and signs in to Google as a Workspace admin on pear's consent page
// while authorizing the connectors. Drive users are linked to members by
// their verified email.
export function DriveConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(driveConnectorQuery({ org }));
  return (
    <section className="flex flex-col gap-6" data-testid="drive-connector">
      <div className="flex items-center gap-2">
        <h2 className="text-lg font-medium">Google Drive</h2>
        {data.connected ? (
          <Badge data-testid="drive-status">Running</Badge>
        ) : (
          <Badge variant="outline" data-testid="drive-status">
            Not running
          </Badge>
        )}
      </div>
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
        <dt className="text-muted-foreground">Redirect URI</dt>
        <dd className="font-mono break-all" data-testid="drive-redirect-uri">
          {data.redirectUri}
        </dd>
      </dl>
      {data.connected ? (
        <ConnectedDrive org={org} view={data} />
      ) : (
        <>
          <DriveClientForm org={org} saved={data.app?.clientId ?? null} />
          {data.app && (
            <p className="text-muted-foreground text-sm">
              Then authorize the connectors above and sign in to Google as a
              Workspace admin on Habitat's consent page.
            </p>
          )}
        </>
      )}
    </section>
  );
}

interface ClientValues {
  clientId: string;
  clientSecret: string;
}

function DriveClientForm({
  org,
  saved,
}: {
  org: string;
  saved: string | null;
}) {
  const queryClient = useQueryClient();
  const { register, handleSubmit } = useForm<ClientValues>({
    defaultValues: { clientId: saved ?? "", clientSecret: "" },
  });
  const save = useMutation({
    mutationFn: (v: ClientValues) => saveDriveClient({ data: { org, ...v } }),
    onSuccess: () => {
      toast.add({ type: "success", title: "Google OAuth client saved" });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "drive", org],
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
        In your organization's Google Cloud project, enable the Drive API and
        the Admin SDK API, set the OAuth consent screen to Internal, and create
        a web application OAuth client with the redirect URI above. Then save
        its ID and secret here.
      </p>
      <Field>
        <FieldLabel htmlFor="drive-client-id">Client ID</FieldLabel>
        <Input
          id="drive-client-id"
          {...register("clientId", { required: true })}
        />
      </Field>
      <Field>
        <FieldLabel htmlFor="drive-client-secret">Client secret</FieldLabel>
        <Input
          id="drive-client-secret"
          type="password"
          autoComplete="off"
          {...register("clientSecret", { required: true })}
        />
        <FieldDescription>
          The secret is kept in Habitat's credential store; the connector never
          sees it.
        </FieldDescription>
      </Field>
      <div>
        <Button
          type="submit"
          variant={saved ? "outline" : "default"}
          disabled={save.isPending}
        >
          Save OAuth client
        </Button>
      </div>
    </form>
  );
}

function ConnectedDrive({
  org,
  view,
}: {
  org: string;
  view: DriveConnectorView;
}) {
  const queryClient = useQueryClient();
  const sync = useMutation({
    mutationFn: () => syncDriveConnector({ data: { org } }),
    onSuccess: () =>
      toast.add({
        type: "success",
        title: "Syncing",
        description: "Changes in Drive show up shortly.",
      }),
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't sync",
        description: e.message,
      }),
  });
  const link = useMutation({
    mutationFn: (identities: Record<string, string>) =>
      linkDriveIdentities({ data: { org, identities } }),
    onSuccess: () => {
      toast.add({
        type: "success",
        title: "Links saved",
        description: "Access updates shortly.",
      });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", "drive", org],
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
    <>
      <div>
        <Button
          variant="outline"
          onClick={() => sync.mutate()}
          disabled={sync.isPending}
        >
          Sync now
        </Button>
      </div>
      <LinkSourceUsers
        org={org}
        users={view.users}
        error={view.usersError}
        identities={view.identities}
        saving={link.isPending}
        onSave={(identities) => link.mutate(identities)}
      />
    </>
  );
}
