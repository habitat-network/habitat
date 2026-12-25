import { useMutation } from "@tanstack/react-query";
import { Badge, Button, toast } from "internal/components/ui";
import { startConnectorSetup } from "@/server/fns/auth";
import type {
  ConnectorsNotice,
  ConnectorState,
  ConnectorStatus,
} from "@/server/connectors/setup";

const STATUS_LABEL: Record<ConnectorStatus, string> = {
  running: "Running",
  noConnection: "No connection",
  notStarted: "Not started",
  notSetUp: "Not set up",
};

const PROBLEM_TEXT: Record<
  NonNullable<ConnectorsNotice["problem"]>,
  (name: string) => string
> = {
  kept: (name) =>
    `${name} wasn't granted everything it needs, so Habitat kept its existing authorization. Authorize it again, or ask an admin whose roles allow it.`,
  notGranted: (name) =>
    `${name} isn't running: your roles don't let you grant everything it needs. Ask an admin who can to set it up.`,
  noConnection: (name) =>
    `${name} isn't running: it has no connection. Set it up again and connect it, or ask an admin whose roles allow it.`,
  notStarted: (name) =>
    `${name} is authorized but couldn't be started. Try again.`,
};

// ConnectorSetup is the heading of one connector: its name, where it stands in
// the group, and the button that starts its setup. That is a sign-in as the
// connector's own client, at whose consent page the admin grants what it asks
// for and picks or connects its source. problem is what went wrong with the
// setup the admin just came back from.
export function ConnectorSetup({
  org,
  connector: { id, name, status },
  problem,
}: {
  org: string;
  connector: ConnectorState;
  problem: ConnectorsNotice["problem"];
}) {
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
          {STATUS_LABEL[status]}
        </Badge>
        <Button
          variant={running ? "outline" : "default"}
          onClick={() => start.mutate()}
          disabled={start.isPending}
        >
          {running ? `Authorize ${name} again` : `Set up ${name}`}
        </Button>
      </div>
      {problem && (
        <p
          role="status"
          className="rounded-md border border-amber-300 bg-amber-50 p-3 text-sm"
          data-testid={`connector-${id}-problem`}
        >
          {PROBLEM_TEXT[problem](name)}
        </p>
      )}
    </div>
  );
}
