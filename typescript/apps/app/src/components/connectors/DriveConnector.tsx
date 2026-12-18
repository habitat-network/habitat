import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { Badge, Button, toast } from "internal/components/ui";
import { LinkSourceUsers } from "@/components/connectors/LinkSourceUsers";
import { driveConnectorQuery } from "@/lib/queries/connectors";
import {
  linkDriveIdentities,
  syncDriveConnector,
  type DriveConnectorView,
} from "@/server/fns/driveConnector";

// The Google Drive connector: the admin authorizes the connectors and signs
// in to Google as a Workspace admin on pear's consent page, through the
// org's own OAuth client or Habitat's (pear keeps them). Drive users are
// linked to members by their verified email.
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
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm"></dl>
      {data.connected ? (
        <ConnectedDrive org={org} view={data} />
      ) : (
        <p
          className="text-muted-foreground text-sm"
          data-testid="drive-next-step"
        >
          {data.available
            ? "Authorize the connectors above and sign in to Google as a Workspace admin on Habitat's consent page."
            : "Habitat has no Google OAuth client for this organization yet. An admin adds the organization's own on Habitat's client page."}
        </p>
      )}
    </section>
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
