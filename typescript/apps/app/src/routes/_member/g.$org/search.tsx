import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import { z } from "zod";
import { Badge, Button, Spinner } from "internal/components/ui";
import {
  CircleAlert,
  Database,
  ExternalLink,
  Search as SearchIcon,
  X,
} from "lucide-react";
import { useState } from "react";
import { McpServerIcon } from "@/components/mcp/McpServerIcon";
import { SearchBar } from "@/components/search/SearchBar";
import { EmptyState, PageHeader } from "@/components/shell/PageHeader";
import { cn } from "@/lib/cn";
import { mcpServersQuery } from "@/lib/queries/mcp";
import { resultLink } from "@/lib/searchLinks";
import {
  backendLabel,
  groupBySource,
  type SourceDisplay,
  type SourceGroup,
  sourceStatus,
} from "@/lib/searchSources";
import { searchGroup, type SearchResultView } from "@/server/fns/mcp";

// Search runs one query across the group's Habitat records and every MCP
// server the member has connected (pear's network.habitat.mcp.search).
// Every backend (one search tool) belongs to a datasource: Habitat's
// records, or one of the group's MCP servers, whose known connector the app
// finds from the tool's id (lib/searchSources). The left column
// filters by source and, within a source with several tools, by tool; the
// middle lists results, each marked with its source; and the right previews
// the selected one.

export const Route = createFileRoute("/_member/g/$org/search")({
  validateSearch: z.object({ q: z.string().optional() }),
  component: SearchPage,
});

function SearchPage() {
  const { org } = Route.useParams();
  const { q = "" } = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  const [hidden, setHidden] = useState<Set<string>>(new Set());
  const [selected, setSelected] = useState<SearchResultView | null>(null);

  const search = useInfiniteQuery({
    queryKey: ["search", org, q],
    enabled: q.trim() !== "",
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      searchGroup({
        data: pageParam ? { org, cursor: pageParam } : { org, query: q },
      }),
    getNextPageParam: (last) => last.cursor ?? undefined,
  });
  const pages = search.data?.pages ?? [];
  const results = pages.flatMap((p) => p.results);
  // The latest page has every backend's current status.
  const backends = pages.at(-1)?.backends ?? [];
  const shown = results.filter((r) => !hidden.has(r.backend));
  // The group's MCP servers, for their descriptions and custom servers'
  // names. Search works without them.
  const servers = useQuery(mcpServersQuery({ org }));
  const sources = groupBySource(
    backends,
    (servers.data ?? []).map((s) => s.server),
  );
  const sourceOf = new Map(
    sources.flatMap((g) =>
      g.backends.map((b) => [b.id, { group: g, backend: b }] as const),
    ),
  );
  const toggle = (ids: string[], on: boolean) =>
    setHidden((h) => {
      const next = new Set(h);
      for (const id of ids) {
        if (on) next.delete(id);
        else next.add(id);
      }
      return next;
    });

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <PageHeader
        title="Search"
        description="Your group's records and your connected tools"
      />
      <div className="border-b p-4">
        <SearchBar
          key={q}
          q={q}
          busy={search.isFetching}
          autoFocus
          className="mx-auto max-w-3xl"
          onSearch={(next) => {
            setSelected(null);
            void navigate({ search: { q: next || undefined } });
          }}
        />
      </div>

      <div className="flex min-h-0 flex-1">
        <aside className="hidden w-60 shrink-0 flex-col gap-1 border-r p-3 md:flex">
          <p className="px-2 pb-1 text-xs font-medium text-muted-foreground">
            Sources
          </p>
          {backends.length === 0 && (
            <p className="px-2 text-sm text-muted-foreground">
              Search to see sources.
            </p>
          )}
          {sources.map((g) => (
            <SourceFilter
              key={g.id}
              group={g}
              hidden={hidden}
              onToggle={toggle}
            />
          ))}
        </aside>

        <div className="flex min-w-0 flex-1 flex-col gap-2 overflow-y-auto p-4">
          {!q ? (
            <EmptyState icon={<SearchIcon />} title="Search your group">
              Docs, files and records in the group, plus results from the MCP
              servers you've connected.
            </EmptyState>
          ) : search.isError ? (
            <EmptyState icon={<CircleAlert />} title="Search failed">
              {search.error.message}
            </EmptyState>
          ) : search.isPending ? null : shown.length === 0 ? (
            <EmptyState icon={<SearchIcon />} title={`No results for “${q}”`} />
          ) : (
            shown.map((r) => {
              const from = sourceOf.get(r.backend);
              return (
                <button
                  key={`${r.backend}:${r.id}`}
                  type="button"
                  onClick={() => setSelected(r)}
                  className={cn(
                    "flex flex-col gap-1 rounded-xl border p-3 text-left hover:bg-muted/50",
                    selected?.id === r.id &&
                      selected.backend === r.backend &&
                      "border-primary bg-primary/5",
                  )}
                >
                  <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
                    {from ? (
                      <>
                        <SourceIcon display={from.group.display} size="sm" />
                        <span className="truncate font-medium text-foreground/80">
                          {from.group.display.name}
                        </span>
                        <span aria-hidden>·</span>
                        <span className="truncate">
                          {backendLabel(from.backend)}
                        </span>
                      </>
                    ) : (
                      <span className="truncate">{r.backend}</span>
                    )}
                  </div>
                  <span className="truncate font-medium">
                    {r.title ?? r.id}
                  </span>
                  {r.snippet && (
                    <p className="line-clamp-2 text-sm text-muted-foreground">
                      {r.snippet}
                    </p>
                  )}
                </button>
              );
            })
          )}
          {search.hasNextPage && (
            <Button
              variant="outline"
              className="self-center"
              disabled={search.isFetchingNextPage}
              onClick={() => search.fetchNextPage()}
            >
              Load more
            </Button>
          )}
        </div>

        {selected && (
          <aside className="hidden w-80 shrink-0 flex-col gap-4 overflow-y-auto border-l p-5 lg:flex">
            <div className="flex items-start justify-between gap-2">
              <h2 className="font-semibold break-words">
                {selected.title ?? selected.id}
              </h2>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label="Close preview"
                onClick={() => setSelected(null)}
              >
                <X />
              </Button>
            </div>
            {(() => {
              const from = sourceOf.get(selected.backend);
              if (!from) {
                return <Badge variant="secondary">{selected.backend}</Badge>;
              }
              const { display } = from.group;
              return (
                <div className="flex items-start gap-3 rounded-lg border p-3">
                  <SourceIcon display={display} />
                  <div className="flex min-w-0 flex-col gap-0.5 text-sm">
                    <span className="font-medium">
                      {display.server ? (
                        <Link
                          to="/g/$org/mcp/$serverId"
                          params={{ org, serverId: display.server }}
                          className="hover:underline"
                        >
                          {display.name}
                        </Link>
                      ) : (
                        display.name
                      )}
                    </span>
                    <span className="text-xs text-muted-foreground">
                      {backendLabel(from.backend)}
                    </span>
                    {display.description && (
                      <span className="text-xs text-muted-foreground">
                        {display.description}
                      </span>
                    )}
                  </div>
                </div>
              );
            })()}
            {selected.snippet && (
              <p className="text-sm whitespace-pre-wrap">{selected.snippet}</p>
            )}
            <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-xs">
              <dt className="text-muted-foreground">Kind</dt>
              <dd>{selected.kind}</dd>
              {selected.collection && (
                <>
                  <dt className="text-muted-foreground">Collection</dt>
                  <dd className="break-all">{selected.collection}</dd>
                </>
              )}
              {selected.space && (
                <>
                  <dt className="text-muted-foreground">Space</dt>
                  <dd className="break-all">{selected.space}</dd>
                </>
              )}
            </dl>
            {(() => {
              const link = resultLink(selected);
              if (!link) return null;
              return (
                <Button
                  variant="outline"
                  render={
                    link.kind === "doc" ? (
                      <Link
                        to="/g/$org/docs/$docId"
                        params={{ org, docId: link.docId }}
                      />
                    ) : (
                      <a href={link.href} target="_blank" rel="noreferrer" />
                    )
                  }
                >
                  <ExternalLink data-icon="inline-start" />
                  Open
                </Button>
              );
            })()}
          </aside>
        )}
      </div>
    </div>
  );
}

// SourceIcon is a source's brand mark: a known connector's logo, Habitat's
// records icon, or a plug for a custom MCP server.
function SourceIcon({
  display,
  size = "md",
}: {
  display: SourceDisplay;
  size?: "sm" | "md";
}) {
  if (size === "sm") {
    return display.isRecords ? (
      <Database className="size-3.5 shrink-0" />
    ) : display.icon ? (
      <img src={display.icon} alt="" className="size-3.5 shrink-0" />
    ) : (
      <McpServerIcon
        icon={null}
        className="size-3.5 bg-transparent [&_svg]:size-3.5"
      />
    );
  }
  return display.isRecords ? (
    <span className="flex size-8 shrink-0 items-center justify-center rounded-lg bg-muted">
      <Database className="size-4" />
    </span>
  ) : (
    <McpServerIcon icon={display.icon} />
  );
}

// SourceFilter toggles every result from one source, and when the source
// has several search tools, each tool's results on their own.
function SourceFilter({
  group,
  hidden,
  onToggle,
}: {
  group: SourceGroup;
  hidden: Set<string>;
  onToggle: (backendIds: string[], on: boolean) => void;
}) {
  const ids = group.backends.map((b) => b.id);
  const onCount = ids.filter((id) => !hidden.has(id)).length;
  const on = onCount > 0;
  const status = sourceStatus(group.backends);
  const single = group.backends.length === 1;
  return (
    <div className="flex flex-col">
      <label
        className="flex cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-sm hover:bg-muted/60"
        title={
          status.status === "failed"
            ? status.backend.error
            : (group.display.description ?? undefined)
        }
      >
        <input
          type="checkbox"
          checked={on}
          ref={(el) => {
            if (el) el.indeterminate = on && onCount < ids.length;
          }}
          onChange={() => onToggle(ids, !on)}
          className="accent-primary"
        />
        <SourceIcon display={group.display} size="sm" />
        <span
          className={cn(
            "flex min-w-0 flex-1 flex-col",
            !on && "text-muted-foreground",
          )}
        >
          <span className="truncate">{group.display.name}</span>
          {single && (
            <span className="truncate text-xs text-muted-foreground">
              {backendLabel(group.backends[0])}
            </span>
          )}
        </span>
        <StatusBadge status={status} />
      </label>
      {!single &&
        group.backends.map((b) => {
          const bOn = !hidden.has(b.id);
          return (
            <label
              key={b.id}
              className="ml-6 flex cursor-pointer items-center gap-2 rounded-lg px-2 py-1 text-xs hover:bg-muted/60"
              title={b.error}
            >
              <input
                type="checkbox"
                checked={bOn}
                onChange={() => onToggle([b.id], !bOn)}
                className="accent-primary"
              />
              <span
                className={cn(
                  "flex-1 truncate",
                  !bOn && "text-muted-foreground",
                )}
              >
                {backendLabel(b)}
              </span>
              <StatusBadge status={sourceStatus([b])} />
            </label>
          );
        })}
    </div>
  );
}

function StatusBadge({ status }: { status: ReturnType<typeof sourceStatus> }) {
  if (status.status === "pending") return <Spinner className="size-3" />;
  if (status.status === "failed") {
    const s = status.backend.status;
    return (
      <span className="text-xs text-destructive">
        {s === "not_connected" ? "not connected" : s}
      </span>
    );
  }
  return (
    <span className="text-xs tabular-nums text-muted-foreground">
      {status.count}
    </span>
  );
}
