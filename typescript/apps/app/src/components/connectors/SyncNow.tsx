import { useMutation } from "@tanstack/react-query";
import { Button, toast } from "internal/components/ui";
import { syncConnectorNow } from "@/server/fns/connectors";

// SyncNow has a connector look for changes at its source. done says what
// happens then.
export function SyncNow({
  org,
  connector,
  done,
}: {
  org: string;
  connector: "drive" | "gong" | "notion" | "salesforce";
  done: string;
}) {
  const sync = useMutation({
    mutationFn: () => syncConnectorNow({ data: { org, connector } }),
    onSuccess: ({ waits }) =>
      toast.add(
        waits
          ? { type: "info", title: "The sync has to wait", description: waits }
          : { type: "success", title: "Syncing", description: done },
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
