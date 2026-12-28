import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { toast } from "internal/components/ui";
import { groupQuery } from "@/lib/queries/groups";
import { setMyConnectionShared } from "@/server/fns/connectors";

// ShareConnection lets the org's connectors read with a member's own
// connection, or stops them.
export function ShareConnection({
  org,
  source,
  name,
  id,
  shared,
}: {
  org: string;
  source: "notion" | "salesforce";
  name: string;
  id: string;
  shared: boolean;
}) {
  const queryClient = useQueryClient();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));
  const orgName = group.name ?? "the group";
  const share = useMutation({
    mutationFn: (shared: boolean) =>
      setMyConnectionShared({ data: { org, connector: source, id, shared } }),
    onSuccess: ({ shared }) => {
      toast.add({
        type: "success",
        title: shared ? "Shared" : "Stopped sharing",
        description: shared
          ? `The connector reads with your ${name} at its next sync.`
          : `The connector no longer reads with your ${name}.`,
      });
      void queryClient.invalidateQueries({
        queryKey: ["connectors", source, org],
      });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't change sharing",
        description: e.message,
      }),
  });
  return (
    <label className="flex items-center gap-2 text-sm">
      <input
        type="checkbox"
        data-testid={`${source}-shared`}
        checked={shared}
        disabled={share.isPending}
        onChange={(e) => share.mutate(e.target.checked)}
      />
      Share with {orgName}'s connectors
    </label>
  );
}
