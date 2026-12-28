import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import {
  createFileRoute,
  Link,
  useLocation,
  useNavigate,
  useRouter,
} from "@tanstack/react-router";
import {
  Badge,
  Button,
  buttonVariants,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Field,
  FieldDescription,
  FieldLabel,
  Input,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
  toast,
} from "internal/components/ui";
import {
  connectionPageUrl,
  readConnectionResult,
  type ConnectionResult,
} from "internal";
import { useMcpConnect } from "internal/mcp";
import { ArrowLeft, Trash2 } from "lucide-react";
import { Suspense, useEffect, useRef } from "react";
import { useForm } from "react-hook-form";
import { McpServerIcon } from "@/components/mcp/McpServerIcon";
import { PageBody, PageHeader } from "@/components/shell/PageHeader";
import {
  AUTH_LABELS,
  mcpServerDisplay,
  providerConnectionName,
} from "@/lib/mcpConnectors";
import { groupQuery } from "@/lib/queries/groups";
import {
  mcpServersQuery,
  mcpToolsQuery,
  pearLinkQuery,
} from "@/lib/queries/mcp";
import {
  connectMcpServer,
  disconnectMcpServer,
  removeMcpServer,
} from "@/server/fns/mcp";

// One MCP server: its details, the member's own connection to it, and the
// tools it offers. A provider's server is connected on pear's connection page,
// which sends the member back here; a custom server is connected from here.

// What the member is told when pear sends them back without a connection.
// Cancelling is their own doing, so it says nothing.
const CONNECT_ERRORS: Record<
  Exclude<Extract<ConnectionResult, { error: string }>["error"], "cancelled">,
  string
> = {
  denied: "The connection was refused.",
  expired: "That sign-in expired. Try connecting again.",
  failed: "Something went wrong. Try connecting again.",
};

export const Route = createFileRoute("/_member/g/$org/mcp/$serverId")({
  loader: ({ context, params }) =>
    Promise.all([
      context.queryClient.ensureQueryData(groupQuery({ org: params.org })),
      context.queryClient.ensureQueryData(mcpServersQuery({ org: params.org })),
      context.queryClient.ensureQueryData(pearLinkQuery({ org: params.org })),
    ]),
  component: ServerPage,
});

function ServerPage() {
  const { org, serverId } = Route.useParams();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));
  const { data: servers } = useSuspenseQuery(mcpServersQuery({ org }));
  const { data: pear } = useSuspenseQuery(pearLinkQuery({ org }));
  const { member } = Route.useRouteContext();
  const pathname = useLocation({ select: (l) => l.pathname });
  const { register, handleSubmit, reset, watch } = useForm<{ token: string }>({
    defaultValues: { token: "" },
  });
  const token = watch("token");
  const found = servers.find((s) => s.server.id === serverId);
  const canConfigure = group.can.configureMcp;
  const invalidate = () =>
    queryClient.invalidateQueries({ queryKey: ["mcp", org] });
  const name = found ? mcpServerDisplay(found.server).name : serverId;

  const connectError = (e: Error) =>
    toast.add({
      type: "error",
      title: `Couldn't connect ${name}`,
      description: e.message,
    });
  useConnectionResult({
    onConnected: () => void invalidate(),
    onError: (message) => connectError(new Error(message)),
  });
  const connect = useMutation({
    mutationFn: () =>
      connectMcpServer({
        data: { org, id: serverId, token: token || undefined },
      }),
    onSuccess: async () => {
      reset();
      await invalidate();
    },
    onError: (e) => connectError(e),
  });
  // An OAuth server's sign-in page opens in a new tab, so this page stays
  // put; it refetches once that tab is done.
  const authorize = useMcpConnect({
    start: async (id: string) =>
      (await connectMcpServer({ data: { org, id } })).authorizationUrl,
    onSettled: () => void invalidate(),
    onError: (e) => connectError(e),
  });
  const disconnect = useMutation({
    mutationFn: () => disconnectMcpServer({ data: { org, id: serverId } }),
    onSuccess: invalidate,
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't disconnect",
        description: e.message,
      }),
  });
  const remove = useMutation({
    mutationFn: () => removeMcpServer({ data: { org, id: serverId } }),
    onSuccess: async () => {
      await invalidate();
      await navigate({ to: "/g/$org/mcp", params: { org } });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't remove server",
        description: e.message,
      }),
  });

  const back = (
    <Button variant="ghost" render={<Link to="/g/$org/mcp" params={{ org }} />}>
      <ArrowLeft data-icon="inline-start" />
      MCP servers
    </Button>
  );
  if (!found) {
    return (
      <>
        <PageHeader title="Server not found">{back}</PageHeader>
        <PageBody>
          <p className="text-sm text-muted-foreground">
            This group has no MCP server called {serverId}.
          </p>
        </PageBody>
      </>
    );
  }
  const { server, connected, connectionId } = found;
  const display = mcpServerDisplay(server);
  const connectionName = providerConnectionName(server);

  return (
    <>
      <PageHeader title={display.name} description={server.description}>
        {back}
        {canConfigure && (
          <Button
            variant="destructive"
            disabled={remove.isPending}
            onClick={() => remove.mutate()}
          >
            <Trash2 data-icon="inline-start" />
            Remove
          </Button>
        )}
      </PageHeader>
      <PageBody className="flex max-w-3xl flex-col gap-6">
        <div className="flex items-center gap-3">
          <McpServerIcon icon={display.icon} className="size-10" />
          <Badge variant={connected ? "default" : "outline"}>
            {connected ? "Connected" : "Not connected"}
          </Badge>
        </div>
        <Card>
          <CardHeader>
            <CardTitle>Your connection</CardTitle>
            <CardDescription>
              {server.authType === "manual"
                ? "This server needs no sign-in, so every member is connected."
                : connected
                  ? "You're connected. Your AI clients can use this server's tools through Habitat."
                  : server.authType === "token"
                    ? "Add your own access token to use this server."
                    : "Sign in with your own account to use this server."}
            </CardDescription>
          </CardHeader>
          {server.authType !== "manual" && (
            <CardContent>
              <form
                className="flex flex-col gap-3"
                onSubmit={handleSubmit(() => connect.mutate())}
              >
                {!connected &&
                  !server.provider &&
                  server.authType === "token" && (
                    <Field>
                      <FieldLabel htmlFor="mcp-token">Access token</FieldLabel>
                      <Input
                        id="mcp-token"
                        type="password"
                        {...register("token")}
                      />
                      <FieldDescription>
                        Stored encrypted and never shown again.
                      </FieldDescription>
                    </Field>
                  )}
                {connected && connectionName && (
                  <FieldDescription>
                    Disconnecting removes your {connectionName} connection from
                    this org.
                  </FieldDescription>
                )}
                <div className="flex gap-2">
                  {connected ? (
                    <Button
                      variant="outline"
                      disabled={disconnect.isPending}
                      type="button"
                      onClick={() => disconnect.mutate()}
                    >
                      Disconnect
                    </Button>
                  ) : server.provider ? (
                    <a
                      className={buttonVariants()}
                      href={connectionPageUrl(
                        {
                          provider: server.provider,
                          org,
                          owner: "member",
                          reconnect: connectionId,
                          returnTo: window.location.origin + pathname,
                        },
                        { ...pear, did: member.did },
                      )}
                    >
                      {connectionId ? "Reconnect" : "Connect"}
                    </a>
                  ) : server.authType === "token" ? (
                    <Button
                      disabled={connect.isPending || !token}
                      type="submit"
                    >
                      Save token
                    </Button>
                  ) : (
                    // Not a submit: the sign-in tab has to open in the
                    // click's own handler, or pop-up blockers stop it.
                    <Button
                      disabled={authorize.connecting}
                      type="button"
                      onClick={() => authorize.connect(serverId)}
                    >
                      Connect
                    </Button>
                  )}
                </div>
              </form>
            </CardContent>
          )}
        </Card>
        <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-2 text-sm">
          <dt className="text-muted-foreground">Id</dt>
          <dd className="font-mono">{server.id}</dd>
          <dt className="text-muted-foreground">Sign-in</dt>
          <dd>{AUTH_LABELS[server.authType] ?? server.authType}</dd>
          {server.url && (
            <>
              <dt className="text-muted-foreground">URL</dt>
              <dd className="break-all font-mono">{server.url}</dd>
            </>
          )}
        </dl>
        <section className="flex flex-col gap-2">
          <h2 className="text-base font-semibold">Tools</h2>
          {connected ? (
            <Suspense
              fallback={
                <p className="text-sm text-muted-foreground">Loading tools…</p>
              }
            >
              <ToolsTable org={org} serverId={serverId} />
            </Suspense>
          ) : (
            <p className="text-sm text-muted-foreground">
              Connect to {display.name} to see its tools.
            </p>
          )}
        </section>
      </PageBody>
    </>
  );
}

// useConnectionResult acts on what pear put on the URL it sent the member back
// to, then takes it off, so reloading the page doesn't act on it again. Anyone
// can write that URL, so nothing on it is shown: it only picks what to do.
function useConnectionResult({
  onConnected,
  onError,
}: {
  onConnected: () => void;
  onError: (message: string) => void;
}) {
  const router = useRouter();
  const { pathname, searchStr, hash } = useLocation();
  // The effect can run again before the URL changes.
  const handled = useRef<string>(undefined);
  useEffect(() => {
    const result = readConnectionResult(searchStr);
    if (!result || handled.current === searchStr) return;
    handled.current = searchStr;
    if (!("error" in result)) {
      onConnected();
    } else if (result.error !== "cancelled") {
      onError(CONNECT_ERRORS[result.error]);
    }
    const rest = new URLSearchParams(searchStr);
    for (const param of ["connection", "provider", "error"]) {
      rest.delete(param);
    }
    const query = rest.size > 0 ? `?${rest}` : "";
    router.history.replace(`${pathname}${query}${hash ? `#${hash}` : ""}`);
  }, [router, pathname, searchStr, hash, onConnected, onError]);
}

function ToolsTable({ org, serverId }: { org: string; serverId: string }) {
  const { data } = useSuspenseQuery(mcpToolsQuery({ org, id: serverId }));
  if (data.error) {
    return (
      <p className="text-sm text-destructive">
        Couldn't list tools: {data.error}
      </p>
    );
  }
  if (data.tools.length === 0) {
    return (
      <p className="text-sm text-muted-foreground">
        This server offers no tools.
      </p>
    );
  }
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Tool</TableHead>
          <TableHead>Description</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {data.tools.map((t) => (
          <TableRow key={t.name}>
            <TableCell className="align-top">
              <p className="font-medium">{t.title ?? t.name}</p>
              {t.title && (
                <p className="font-mono text-xs text-muted-foreground">
                  {t.name}
                </p>
              )}
            </TableCell>
            <TableCell className="whitespace-normal text-muted-foreground">
              {t.description}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
