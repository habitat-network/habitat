import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { Button, toast } from "internal/components/ui";
import {
  SourceConnectorCard,
  type SourceConnectorLabels,
} from "@/components/connectors/SourceConnectorCard";
import {
  monthOf,
  SINCE_CHOICES,
  sinceOf,
  type SinceChoice,
  unlinkedLine,
} from "@/lib/gongConnector";
import { gongConnectorQuery } from "@/lib/queries/connectors";
import {
  linkGongIdentities,
  setGongSince,
  syncGongConnector,
} from "@/server/fns/gongConnector";

const LABELS: SourceConnectorLabels = {
  title: "Gong",
  nextStep: {
    available:
      "Authorize the connectors above and sign in to Gong as a tech admin on Habitat's consent page.",
    unavailable:
      "Habitat has no Gong integration for this organization yet. An admin adds the organization's own on Habitat's client page.",
  },
};

// The Gong connector: the admin authorizes the connectors and signs in to
// Gong as a tech admin on pear's consent page. Gong users are linked to
// members by their verified email, or by hand here.
export function GongConnector({ org }: { org: string }) {
  const { data } = useSuspenseQuery(gongConnectorQuery({ org }));
  const { mirrored } = data;
  const unlinked = unlinkedLine(data.users, data.identities);
  return (
    <SourceConnectorCard
      source="gong"
      org={org}
      labels={LABELS}
      view={data}
      onLink={(identities) => linkGongIdentities({ data: { org, identities } })}
      actions={
        mirrored && (
          <div className="flex flex-col gap-4">
            <ul
              className="flex flex-col gap-1 text-sm"
              data-testid="gong-progress"
            >
              {mirrored.progress.map((line) => (
                <li key={line}>{line}</li>
              ))}
            </ul>
            <div className="flex flex-wrap items-center gap-4">
              <SyncNow org={org} />
              <MirrorSince
                org={org}
                since={mirrored.since}
                choice={mirrored.choice}
              />
            </div>
            <p className="text-muted-foreground text-sm">
              A shorter time removes nothing that is already here.
            </p>
            {unlinked && (
              <p className="text-sm" data-testid="gong-unlinked">
                {unlinked}
              </p>
            )}
          </div>
        )
      }
    />
  );
}

function SyncNow({ org }: { org: string }) {
  const sync = useMutation({
    mutationFn: () => syncGongConnector({ data: { org } }),
    onSuccess: ({ waits }) =>
      toast.add(
        waits
          ? { type: "info", title: "The sync has to wait", description: waits }
          : {
              type: "success",
              title: "Syncing",
              description: "New calls in Gong show up shortly.",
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
    <Button
      variant="outline"
      onClick={() => sync.mutate()}
      disabled={sync.isPending}
    >
      Sync now
    </Button>
  );
}

function MirrorSince({
  org,
  since,
  choice,
}: {
  org: string;
  since: string;
  choice: SinceChoice | null;
}) {
  const queryClient = useQueryClient();
  const save = useMutation({
    mutationFn: (next: SinceChoice) =>
      setGongSince({ data: { org, since: sinceOf(next, Date.now()) } }),
    onSuccess: () => {
      toast.add({ type: "success", title: "Saved" });
      return queryClient.invalidateQueries({
        queryKey: ["connectors", "gong", org],
      });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't save",
        description: e.message,
      }),
  });
  // The one just chosen, until the page has it from the server.
  const shown = (save.isPending ? save.variables : choice) ?? "";
  return (
    <label className="flex items-center gap-2 text-sm">
      Mirror calls from
      <select
        className="border-input bg-background h-8 rounded-md border px-2 text-sm"
        data-testid="gong-since"
        value={shown}
        disabled={save.isPending}
        onChange={(e) => save.mutate(e.target.value as SinceChoice)}
      >
        {/* Chosen long ago: a year back then is more than a year now. */}
        {shown === "" && (
          <option value="" disabled>
            Since {monthOf(since)}
          </option>
        )}
        {SINCE_CHOICES.map(({ id, label }) => (
          <option key={id} value={id}>
            {label}
          </option>
        ))}
      </select>
    </label>
  );
}
