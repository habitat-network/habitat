import { useInfiniteQuery, useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";
import { UserAvatar } from "internal";
import {
  Badge,
  Button,
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  Spinner,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
  ToggleGroup,
  ToggleGroupItem,
} from "internal/components/ui";
import { History } from "lucide-react";
import { useState } from "react";
import {
  EmptyState,
  PageBody,
  PageHeader,
} from "@/components/shell/PageHeader";
import { MCP_TABS, SectionTabs } from "@/components/shell/SectionTabs";
import { useProfiles } from "@/hooks/useProfiles";
import { groupQuery } from "@/lib/queries/groups";
import { mcpToolCallsQuery } from "@/lib/queries/mcp";
import type { McpToolCallView } from "@/server/fns/mcp";

// MCP activity: the audit log of tool calls made through the group's MCP
// endpoint, newest first. Members whose roles configure MCP servers see
// everyone's calls (or only their own, with the toggle); everyone else sees
// only the calls they made. Click a row for its arguments and error.

const searchSchema = z.object({
  who: z.enum(["everyone", "me"]).optional(),
});

export const Route = createFileRoute("/_member/g/$org/activity")({
  validateSearch: searchSchema,
  loader: ({ context, params }) =>
    context.queryClient.ensureQueryData(groupQuery({ org: params.org })),
  component: ActivityPage,
});

const OUTCOMES: Record<
  string,
  { label: string; variant: "outline" | "destructive" | "secondary" }
> = {
  ok: { label: "OK", variant: "outline" },
  toolError: { label: "Tool error", variant: "secondary" },
  error: { label: "Failed", variant: "destructive" },
};

function ActivityPage() {
  const { org } = Route.useParams();
  const { who } = Route.useSearch();
  const navigate = Route.useNavigate();
  const { data: group } = useSuspenseQuery(groupQuery({ org }));
  const seesAll = group.can.configureMcp;
  const onlyMine = !seesAll || who === "me";

  const calls = useInfiniteQuery(mcpToolCallsQuery({ org, mine: onlyMine }));
  const rows = calls.data?.pages.flatMap((p) => p.calls) ?? [];
  const getActor = useProfiles(
    org,
    rows.flatMap((c) => (c.authorizer ? [c.actor, c.authorizer] : [c.actor])),
  );
  const [open, setOpen] = useState<McpToolCallView | null>(null);

  return (
    <>
      <PageHeader
        title="MCP"
        description={
          seesAll
            ? "Tool calls AI clients made through Habitat for this group"
            : "Tool calls your AI clients made through Habitat for this group"
        }
      >
        {seesAll && (
          <ToggleGroup
            value={[onlyMine ? "me" : "everyone"]}
            onValueChange={(v: string[]) =>
              v[0] &&
              navigate({
                search: { who: v[0] === "me" ? "me" : undefined },
                replace: true,
              })
            }
            variant="outline"
            size="sm"
          >
            <ToggleGroupItem value="everyone">Everyone</ToggleGroupItem>
            <ToggleGroupItem value="me">Only me</ToggleGroupItem>
          </ToggleGroup>
        )}
      </PageHeader>
      <SectionTabs org={org} tabs={MCP_TABS} />
      <PageBody>
        {calls.isPending ? (
          <div className="flex justify-center py-12">
            <Spinner />
          </div>
        ) : calls.isError ? (
          <EmptyState icon={<History />} title="Couldn't load activity">
            {calls.error.message}
          </EmptyState>
        ) : rows.length === 0 ? (
          <EmptyState icon={<History />} title="No tool calls yet">
            Calls show up here once an AI client connected to this group's MCP
            endpoint uses a tool.
          </EmptyState>
        ) : (
          <>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>When</TableHead>
                  <TableHead>Member</TableHead>
                  <TableHead>Client</TableHead>
                  <TableHead>Tool</TableHead>
                  <TableHead>Result</TableHead>
                  <TableHead className="text-right">Duration</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((call) => {
                  const person = getActor(call.authorizer ?? call.actor);
                  const outcome = OUTCOMES[call.outcome] ?? {
                    label: call.outcome,
                    variant: "outline" as const,
                  };
                  return (
                    <TableRow
                      key={call.id}
                      className="cursor-pointer"
                      onClick={() => setOpen(call)}
                    >
                      <TableCell
                        className="whitespace-nowrap text-muted-foreground"
                        title={new Date(call.calledAt).toLocaleString()}
                      >
                        {formatWhen(call.calledAt)}
                      </TableCell>
                      <TableCell>
                        <div className="flex items-center gap-2">
                          <UserAvatar actor={person} size="sm" />
                          <span className="max-w-40 truncate">
                            {actorName(person)}
                          </span>
                          {call.authorizer && (
                            <Badge variant="outline">as group</Badge>
                          )}
                        </div>
                      </TableCell>
                      <TableCell className="max-w-40 truncate">
                        {call.client.name ?? (
                          <span className="text-muted-foreground">Unknown</span>
                        )}
                      </TableCell>
                      <TableCell>
                        <ToolName call={call} />
                      </TableCell>
                      <TableCell>
                        <Badge variant={outcome.variant}>{outcome.label}</Badge>
                      </TableCell>
                      <TableCell className="text-right whitespace-nowrap text-muted-foreground tabular-nums">
                        {formatDuration(call.durationMs)}
                      </TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
            {calls.hasNextPage && (
              <div className="flex justify-center pt-4">
                <Button
                  variant="outline"
                  disabled={calls.isFetchingNextPage}
                  onClick={() => calls.fetchNextPage()}
                >
                  {calls.isFetchingNextPage && (
                    <Spinner data-icon="inline-start" />
                  )}
                  Load more
                </Button>
              </div>
            )}
          </>
        )}
      </PageBody>
      <ToolCallDialog
        call={open}
        personName={
          open ? actorName(getActor(open.authorizer ?? open.actor)) : ""
        }
        onClose={() => setOpen(null)}
      />
    </>
  );
}

// ToolName shows the tool a client called and, for a connected server's
// tool reached through call_tool, the tool that ran.
function ToolName({ call }: { call: McpToolCallView }) {
  if (!call.server) {
    return <span className="font-mono text-xs">{call.tool}</span>;
  }
  return (
    <div className="flex items-center gap-1.5">
      <Badge variant="secondary">{call.server}</Badge>
      <span className="font-mono text-xs">{call.serverTool}</span>
      {call.tool === "call_tool" && (
        <span className="text-xs text-muted-foreground">via call_tool</span>
      )}
    </div>
  );
}

function ToolCallDialog({
  call,
  personName,
  onClose,
}: {
  call: McpToolCallView | null;
  personName: string;
  onClose: () => void;
}) {
  return (
    <Dialog open={call !== null} onOpenChange={(o) => !o && onClose()}>
      {call && (
        <DialogContent className="sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle className="font-mono">
              {call.server ? `${call.server}:${call.serverTool}` : call.tool}
            </DialogTitle>
            <DialogDescription>
              {new Date(call.calledAt).toLocaleString()}
            </DialogDescription>
          </DialogHeader>
          <dl className="grid grid-cols-[max-content_1fr] gap-x-6 gap-y-2 text-sm">
            <Detail label="Member">
              {personName}
              {call.authorizer && (
                <span className="text-muted-foreground">
                  {" "}
                  (authorized a session as the group)
                </span>
              )}
            </Detail>
            <Detail label="Client">
              {call.client.name ?? "Unknown"}
              {call.client.implementation &&
                call.client.implementation !== call.client.name && (
                  <span className="text-muted-foreground">
                    {" "}
                    · {call.client.implementation}
                  </span>
                )}
            </Detail>
            {call.client.id && (
              <Detail label="Client ID">
                <span className="font-mono text-xs break-all">
                  {call.client.id}
                </span>
              </Detail>
            )}
            {call.tool !==
              (call.server
                ? `${call.server}:${call.serverTool}`
                : call.tool) && (
              <Detail label="Called as">
                <span className="font-mono text-xs">{call.tool}</span>
              </Detail>
            )}
            <Detail label="Result">
              {OUTCOMES[call.outcome]?.label ?? call.outcome} ·{" "}
              {formatDuration(call.durationMs)}
              {call.resultBytes > 0 && ` · ${formatBytes(call.resultBytes)}`}
            </Detail>
            {call.sessionId && (
              <Detail label="Session">
                <span className="font-mono text-xs break-all">
                  {call.sessionId}
                </span>
              </Detail>
            )}
          </dl>
          {call.error && (
            <div className="flex flex-col gap-1.5">
              <p className="text-sm font-medium">Error</p>
              <p className="rounded-xl bg-destructive/10 p-3 text-sm whitespace-pre-wrap text-destructive">
                {call.error}
              </p>
            </div>
          )}
          {call.arguments && (
            <div className="flex flex-col gap-1.5">
              <p className="text-sm font-medium">
                Arguments
                {call.argumentsTruncated && (
                  <span className="font-normal text-muted-foreground">
                    {" "}
                    (cut at 8 KB)
                  </span>
                )}
              </p>
              <CodeBlock size="sm" className="max-h-72 overflow-auto">
                <CodeBlockActions>
                  <CodeBlockCopyButton value={call.arguments} />
                </CodeBlockActions>
                <CodeBlockContent aria-label="Arguments">
                  {prettyJson(call.arguments, call.argumentsTruncated)}
                </CodeBlockContent>
              </CodeBlock>
            </div>
          )}
        </DialogContent>
      )}
    </Dialog>
  );
}

function Detail({
  label,
  children,
}: {
  label: string;
  children: React.ReactNode;
}) {
  return (
    <>
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="min-w-0">{children}</dd>
    </>
  );
}

function actorName(a: { did: string; displayName?: string; handle?: string }) {
  return a.displayName || a.handle || a.did;
}

function prettyJson(raw: string, truncated: boolean): string {
  if (truncated) return raw;
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}

const relative = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

// formatWhen is how long ago iso was, for the last day, else its date.
function formatWhen(iso: string): string {
  const then = new Date(iso);
  const seconds = Math.round((then.getTime() - Date.now()) / 1000);
  if (seconds > -60) return relative.format(seconds, "second");
  if (seconds > -3600)
    return relative.format(Math.round(seconds / 60), "minute");
  if (seconds > -86400)
    return relative.format(Math.round(seconds / 3600), "hour");
  return then.toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "numeric",
    minute: "2-digit",
  });
}

function formatDuration(ms: number): string {
  return ms < 1000 ? `${ms} ms` : `${(ms / 1000).toFixed(1)} s`;
}

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}
