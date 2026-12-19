import { useMutation, useSuspenseQuery } from "@tanstack/react-query";
import { Button, toast } from "internal/components/ui";
import {
  SourceConnectorCard,
  type SourceConnectorLabels,
} from "@/components/connectors/SourceConnectorCard";
import { driveConnectorQuery } from "@/lib/queries/connectors";
import {
  linkDriveIdentities,
  syncDriveConnector,
} from "@/server/fns/driveConnector";

const LABELS: SourceConnectorLabels = {
  title: "Google Drive",
  nextStep: {
    available:
      "Authorize the connectors above and sign in to Google as a Workspace admin on Habitat's consent page.",
    unavailable:
      "Habitat has no Google OAuth client for this organization yet. An admin adds the organization's own on Habitat's client page.",
  },
};

// The Google Drive connector: the admin authorizes the connectors and signs
// in to Google as a Workspace admin on pear's consent page, through the
// org's own OAuth client or Habitat's (pear keeps them). Drive users are
// linked to members by their verified email.
export function DriveConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(driveConnectorQuery({ org }));
  return (
    <SourceConnectorCard
      source="drive"
      org={org}
      labels={LABELS}
      view={data}
      onLink={(identities) =>
        linkDriveIdentities({ data: { org, identities } })
      }
      actions={<SyncNow org={org} />}
    />
  );
}

function SyncNow({ org }: { org: string }) {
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
