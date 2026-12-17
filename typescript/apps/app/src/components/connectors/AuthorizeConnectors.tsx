import { useMutation } from "@tanstack/react-query";
import { Badge, Button, toast } from "internal/components/ui";
import { startGroupConnect, type ConnectorsNotice } from "@/server/fns/auth";
import type {
  ConnectorState,
  ConnectorStatus,
} from "@/server/connectors/setup";

const STATUS_LABEL: Record<ConnectorStatus, string> = {
  running: "Running",
  noConnection: "No connection",
  notAuthorized: "Not authorized",
};

// AuthorizeConnectors lists each connector's state and starts the group's
// sign-in with the connectors' credential scopes. Pear's consent page
// grants only what the admin's roles may, and lets them pick or connect each
// source. It also says what the last sign-in couldn't do.
export function AuthorizeConnectors({
  org,
  connectors,
  notice,
}: {
  org: string;
  connectors: ConnectorState[];
  notice: ConnectorsNotice;
}) {
  const start = useMutation({
    mutationFn: () =>
      startGroupConnect({ data: { org, returnTo: "connectors" } }),
    onSuccess: ({ redirectUrl }) => window.location.assign(redirectUrl),
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't start authorizing",
        description: e.message,
      }),
  });
  const nameOf = (ids: string | undefined) =>
    (ids ?? "")
      .split(",")
      .filter(Boolean)
      .map((id) => connectors.find((c) => c.id === id)?.name ?? id)
      .join(", ");
  const kept = nameOf(notice.kept);
  const missing = nameOf(notice.missing);
  const allRunning = connectors.every((c) => c.status === "running");
  return (
    <section className="flex flex-col gap-4" data-testid="connectors-authorize">
      {kept && (
        <p
          role="status"
          className="rounded-md border border-amber-300 bg-amber-50 p-3 text-sm"
          data-testid="connectors-kept"
        >
          Your roles don't let you grant {kept}, so Habitat kept the group's
          existing authorization. Ask an admin who can grant it to authorize the
          connectors.
        </p>
      )}
      {!kept && missing && (
        <p
          role="status"
          className="rounded-md border border-amber-300 bg-amber-50 p-3 text-sm"
          data-testid="connectors-missing"
        >
          {missing} isn't running: the authorization didn't grant it, or no
          connection was picked for it. An admin whose roles can grant it has to
          authorize the connectors and connect it.
        </p>
      )}
      <ul className="flex flex-col gap-2 text-sm">
        {connectors.map((c) => (
          <li
            key={c.id}
            className="flex items-center gap-2"
            data-testid={`connector-${c.id}`}
          >
            <span className="font-medium">{c.name}</span>
            <Badge variant={c.status === "running" ? "default" : "outline"}>
              {STATUS_LABEL[c.status]}
            </Badge>
          </li>
        ))}
      </ul>
      <div>
        <Button
          variant={allRunning ? "outline" : "default"}
          onClick={() => start.mutate()}
          disabled={start.isPending}
        >
          Authorize connectors
        </Button>
      </div>
    </section>
  );
}
