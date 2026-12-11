import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import {
  Button,
  Card,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
  Item,
  ItemContent,
  ItemMedia,
  ItemTitle,
  toast,
} from "internal/components/ui";
import { useMcpConnect } from "internal/mcp";
import {
  ArrowRight,
  ChevronRight,
  CircleCheck,
  CircleDashed,
} from "lucide-react";
import { useState } from "react";
import { cn } from "@/lib/cn";
import { McpServerIcon } from "@/components/mcp/McpServerIcon";
import { mcpServerDisplay, sortMcpServers } from "@/lib/mcpConnectors";
import { McpConnectCard } from "@/components/mcp/McpConnectCard";
import { mcpServersQuery, orgMcpUrlQuery } from "@/lib/queries/mcp";
import { groupHasContentQuery } from "@/lib/queries/groups";
import { SearchBar } from "@/components/search/SearchBar";
import { PageBody, PageHeader } from "@/components/shell/PageHeader";
import { connectMcpServer, type McpServerView } from "@/server/fns/mcp";
import { createDoc } from "@/server/fns/docs";

// The org's index: Home — search across the group, and the group's
// AI-facing servers its members haven't connected yet.

export const Route = createFileRoute("/_member/g/$org/")({
  loader: ({ context, params }) =>
    Promise.all([
      context.queryClient.ensureQueryData(mcpServersQuery({ org: params.org })),
      context.queryClient.ensureQueryData(orgMcpUrlQuery({ org: params.org })),
    ]),
  component: HomePage,
});

function HomePage() {
  const { org } = Route.useParams();
  const navigate = useNavigate();

  const queryClient = useQueryClient();
  const { data } = useSuspenseQuery(mcpServersQuery({ org }));
  const { data: mcpUrl } = useSuspenseQuery(orgMcpUrlQuery({ org }));
  const servers = sortMcpServers(data);
  const unconnected = servers.filter((s) => !s.connected);
  const allConnected = servers.length > 0 && unconnected.length === 0;
  // Search covers docs, uploads and connected MCP servers; with none of
  // those, say so. The content check doesn't hold up the page: until it
  // answers, the placeholder stays the default.
  const { data: hasContent } = useQuery(groupHasContentQuery({ org }));
  const nothingToSearch =
    hasContent === false && !servers.some((s) => s.connected);
  // Controlled state: the collapse is open when the user last toggled it,
  // or by default when servers are pending or unconnected, and closed when
  // everything is connected.
  const [userOpen, setUserOpen] = useState<boolean | null>(null);
  const open = userOpen ?? !allConnected;
  const invalidateMcp = () =>
    queryClient.invalidateQueries({ queryKey: ["mcp", org] });
  const connectError = (e: Error) =>
    toast.add({
      type: "error",
      title: "Couldn't connect server",
      description: e.message,
    });
  // An OAuth server hands back the provider's sign-in page, which opens in a
  // new tab so this page stays put; it refetches once that tab is done.
  const authorize = useMcpConnect({
    start: async (id: string) =>
      (await connectMcpServer({ data: { org, id } })).authorizationUrl,
    onSettled: () => void invalidateMcp(),
    onError: connectError,
  });
  const connect = useMutation({
    mutationFn: (server: McpServerView["server"]) =>
      connectMcpServer({ data: { org, id: server.id } }),
    onSuccess: invalidateMcp,
    onError: connectError,
  });

  const newDoc = useMutation({
    mutationFn: () => createDoc({ data: { org } }),
    onSuccess: async ({ docId }) => {
      await queryClient.invalidateQueries({ queryKey: ["docs", org] });
      await navigate({ to: "/g/$org/docs/$docId", params: { org, docId } });
    },
    onError: (e) =>
      toast.add({
        type: "error",
        title: "Couldn't create a doc",
        description: e.message,
      }),
  });

  return (
    <>
      <PageHeader title="Home" />
      <PageBody className="flex max-w-3xl flex-col gap-6">
        <p>
          Welcome to your organization's hub for members, data, and apps. Join
          us on{" "}
          <a
            href="https://discord.gg/6bhj73CSrr"
            className="underline underline-offset-2 hover:text-foreground"
          >
            Discord
          </a>{" "}
          or{" "}
          <a
            href="https://calendly.com/arushi-habitat/30min"
            className="underline underline-offset-2 hover:text-foreground"
          >
            talk to us
          </a>{" "}
          about using Habitat for work.{" "}
        </p>
        <SearchBar
          placeholder={
            nothingToSearch ? "You have nothing to search!" : undefined
          }
          onSearch={(q) =>
            void navigate({
              to: "/g/$org/search",
              params: { org },
              search: { q: q || undefined },
            })
          }
        />
        {/* Next steps under the search bar: start a doc, or go to the
            group's files. */}
        <Card size="sm" className="px-2">
          <Button
            variant="ghost"
            className="w-full justify-between"
            render={<Link to="/g/$org/files" params={{ org }} />}
          >
            Go to files
            <p className="text-sm text-muted-foreground">
              A shared drive for collaborative documents and shared context.
            </p>
            <ArrowRight />
          </Button>
          <Button
            variant="ghost"
            className="w-full justify-between"
            disabled={newDoc.isPending}
            onClick={() => newDoc.mutate()}
          >
            Create a document
            <ArrowRight />
          </Button>
        </Card>
        <Card size="sm">
          <Collapsible open={open} onOpenChange={setUserOpen} className="px-2">
            <CollapsibleTrigger
              render={
                <Button variant="ghost" className="justify-between w-full">
                  Connections
                  <span className="flex items-center gap-2">
                    {allConnected && (
                      <span className="flex items-center gap-1 text-sm text-emerald-600">
                        All connected
                        <CircleCheck className="size-4" />
                      </span>
                    )}
                    <ChevronRight
                      className={cn(
                        "size-4 transition-transform",
                        open ? "rotate-90" : "",
                      )}
                    />
                  </span>
                </Button>
              }
            ></CollapsibleTrigger>
            <CollapsibleContent className="py-1">
              {servers.length > 0 ? (
                <div className="flex gap-3 overflow-x-auto">
                  {servers.map((s) => (
                    <ServerItem
                      key={s.server.id}
                      server={s.server}
                      connected={s.connected}
                      disabled={connect.isPending || authorize.connecting}
                      onConnect={() =>
                        // A token server needs the member's token, which
                        // its own page asks for.
                        s.server.authType === "token"
                          ? void navigate({
                              to: "/g/$org/mcp/$serverId",
                              params: { org, serverId: s.server.id },
                            })
                          : s.server.authType === "manual"
                            ? connect.mutate(s.server)
                            : authorize.connect(s.server.id)
                      }
                    />
                  ))}
                </div>
              ) : (
                <div className="flex p-2 items-center flex-col gap-2">
                  <span className="text-muted-foreground">
                    No connections for this organization
                  </span>
                  <Button render={<Link to="/g/$org/mcp" params={{ org }} />}>
                    Add MCP servers
                  </Button>
                </div>
              )}
              {servers.length > 0 && (
                <Button
                  variant="link"
                  render={<Link to="/g/$org/mcp" params={{ org }} />}
                  size="sm"
                  className="ml-auto"
                >
                  MCP servers
                  <ArrowRight data-icon="inline-end" />
                </Button>
              )}
            </CollapsibleContent>
          </Collapsible>
        </Card>
        <McpConnectCard url={mcpUrl} />
      </PageBody>
    </>
  );
}

// ServerItem is one server in the horizontal scroll: the server's icon and
// display name, and a circle — dashed while it's pending, checked once
// connected. Clicking a pending server starts connecting it.
function ServerItem({
  server,
  connected,
  disabled,
  onConnect,
}: {
  server: McpServerView["server"];
  connected: boolean;
  disabled?: boolean;
  onConnect: () => void;
}) {
  const display = mcpServerDisplay(server);
  return (
    <Item
      variant="outline"
      size="xs"
      render={
        connected ? undefined : <button type="button" disabled={disabled} />
      }
      onClick={connected ? undefined : onConnect}
      className={cn(
        "w-auto shrink-0",
        // Item only highlights an <a> on hover, so the button gets it here.
        connected
          ? "cursor-default"
          : "cursor-pointer transition-colors hover:bg-muted disabled:cursor-default disabled:hover:bg-transparent",
      )}
    >
      <ItemMedia>
        <McpServerIcon icon={display.icon} className="size-6 bg-transparent" />
      </ItemMedia>
      <ItemContent>
        <ItemTitle>{display.name}</ItemTitle>
      </ItemContent>
      <ItemMedia>
        {connected ? (
          <CircleCheck className="size-4 text-emerald-600" />
        ) : (
          <CircleDashed className="size-4 text-muted-foreground" />
        )}
      </ItemMedia>
    </Item>
  );
}
