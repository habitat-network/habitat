import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Badge, Button, toast } from "internal/components/ui";
import { ReadFailure } from "@/components/connectors/ReadFailure";
import {
  type ListedConnector,
  problemText,
  type SetupProblem,
  STATE_UNREADABLE,
  statusLabel,
} from "@/lib/connectors";
import { startConnectorSetup } from "@/server/fns/connectors";

// ConnectorSetup is the heading of one connector: its name, where it stands in
// the group, and the button that starts its setup. That sends the admin to the
// service that runs it and to pear's consent page, where they grant what it
// asks for and pick or connect its source. problem is what went wrong with the
// setup the admin just came back from.
export function ConnectorSetup({
  org,
  connector: { id, name, status },
  problem,
}: {
  org: string;
  connector: ListedConnector;
  problem: SetupProblem | undefined;
}) {
  const queryClient = useQueryClient();
  const start = useMutation({
    mutationFn: () => startConnectorSetup({ data: { org, connector: id } }),
    onSuccess: ({ redirectUrl }) => window.location.assign(redirectUrl),
    onError: (e) =>
      toast.add({
        type: "error",
        title: `Couldn't start setting up ${name}`,
        description: e.message,
      }),
  });
  const running = status === "running";
  return (
    <div className="flex flex-col gap-4" data-testid={`connector-${id}`}>
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="text-lg font-medium">{name}</h2>
        <Badge
          variant={running ? "default" : "outline"}
          data-testid={`connector-${id}-status`}
        >
          {statusLabel(status)}
        </Badge>
        <Button
          variant={running ? "outline" : "default"}
          onClick={() => start.mutate()}
          disabled={start.isPending}
        >
          {running ? `Authorize ${name} again` : `Set up ${name}`}
        </Button>
      </div>
      {problem && <SetupNotice id={id} name={name} problem={problem} />}
      {status === "unknown" && (
        <ReadFailure
          message={STATE_UNREADABLE}
          onRetry={() =>
            queryClient.invalidateQueries({ queryKey: ["connectors"] })
          }
        />
      )}
    </div>
  );
}

// SetupNotice says what went wrong with the setup of a connector.
export function SetupNotice({
  id,
  name,
  problem,
}: {
  id: string;
  name: string;
  problem: SetupProblem;
}) {
  return (
    <p
      role="status"
      className="rounded-md border border-amber-300 bg-amber-50 p-3 text-sm"
      data-testid={`connector-${id}-problem`}
    >
      {problemText(problem, name)}
    </p>
  );
}
