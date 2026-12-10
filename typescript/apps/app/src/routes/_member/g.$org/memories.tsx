import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, useNavigate } from "@tanstack/react-router";
import {
  Button,
  Card,
  InputGroup,
  InputGroupAddon,
  InputGroupInput,
  ToggleGroup,
  ToggleGroupItem,
} from "internal/components/ui";
import { Brain, Search as SearchIcon, X } from "lucide-react";
import { useState } from "react";
import { z } from "zod";
import { Markdown } from "@/components/Markdown";
import { EmptyState, PageHeader } from "@/components/shell/PageHeader";
import { cn } from "@/lib/cn";
import { memoriesQuery } from "@/lib/queries/memories";
import type { MemoryView } from "@/server/fns/memories";

// Memories are what assistants connected to Habitat over MCP have saved for
// the group. The server only returns the ones the member can read; this
// page narrows that list by search and audience and shows one in full.

const Search = z.object({
  filter: z.enum(["all", "everyone", "other"]).optional(),
  selected: z.string().optional(),
});

export const Route = createFileRoute("/_member/g/$org/memories")({
  validateSearch: Search,
  loader: ({ context, params }) =>
    context.queryClient.ensureQueryData(memoriesQuery({ org: params.org })),
  component: MemoriesPage,
});

// New memories land in D1 as the indexer sees them, so the list is polled.
const POLL_MS = 10_000;

type Filter = NonNullable<z.infer<typeof Search>["filter"]>;

const FILTERS: { value: Filter; label: string }[] = [
  { value: "all", label: "All" },
  { value: "everyone", label: "Shared with everyone" },
  { value: "other", label: "Private & shared with me" },
];

// audienceLabel is who can see a memory. A members count already includes
// the memory's creator.
function audienceLabel(a: MemoryView["audience"]): string {
  switch (a.kind) {
    case "everyone":
      return "Everyone";
    case "private":
      return "Private";
    case "members":
      return `${a.count} people`;
  }
}

// memoryTitle is a memory's title, else the first non-empty line of its
// content.
function memoryTitle(m: MemoryView): string {
  if (m.title?.trim()) return m.title.trim();
  const line = m.content.split("\n").find((l) => l.trim() !== "");
  return line?.trim() ?? "Untitled";
}

// filterMemories narrows memories to those matching the audience filter and,
// case-insensitively, the search text in their title or content.
function filterMemories(
  memories: MemoryView[],
  filter: Filter,
  text: string,
): MemoryView[] {
  const needle = text.trim().toLowerCase();
  return memories.filter((m) => {
    if (filter === "everyone" && m.audience.kind !== "everyone") return false;
    if (filter === "other" && m.audience.kind === "everyone") return false;
    if (!needle) return true;
    return `${m.title ?? ""}\n${m.content}`.toLowerCase().includes(needle);
  });
}

function MemoriesPage() {
  const { org } = Route.useParams();
  const { member } = Route.useRouteContext();
  const search = Route.useSearch();
  const filter = search.filter ?? "all";
  const navigate = useNavigate({ from: Route.fullPath });
  const [text, setText] = useState("");
  const { data } = useSuspenseQuery({
    ...memoriesQuery({ org }),
    refetchInterval: POLL_MS,
  });
  const shown = filterMemories(data.memories, filter, text);
  const selected = shown.find((m) => m.uri === search.selected) ?? null;
  const setSearch = (patch: z.infer<typeof Search>) =>
    navigate({ search: (s) => ({ ...s, ...patch }), replace: true });

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <PageHeader title="Memories">
        <InputGroup className="w-64">
          <InputGroupAddon>
            <SearchIcon />
          </InputGroupAddon>
          <InputGroupInput
            aria-label="Search memories"
            placeholder="Search memories"
            value={text}
            onChange={(e) => setText(e.target.value)}
          />
        </InputGroup>
      </PageHeader>

      <div className="flex min-h-0 flex-1">
        <div className="flex min-w-0 flex-1 flex-col gap-4 overflow-y-auto p-6">
          {data.memories.length === 0 ? (
            <EmptyState icon={<Brain />} title="No memories yet">
              No memories yet. Assistants connected to Habitat over MCP can save
              memories here.
            </EmptyState>
          ) : (
            <>
              <ToggleGroup
                value={[filter]}
                onValueChange={(v: string[]) =>
                  v[0] && setSearch({ filter: v[0] as Filter })
                }
                variant="outline"
                size="sm"
                className="self-start"
              >
                {FILTERS.map((f) => (
                  <ToggleGroupItem key={f.value} value={f.value}>
                    {f.label}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              {shown.length === 0 ? (
                <p className="text-sm text-muted-foreground">
                  No memories match.
                </p>
              ) : (
                <Card className="gap-0 divide-y overflow-hidden p-0">
                  {shown.map((m) => (
                    <MemoryRow
                      key={m.uri}
                      memory={m}
                      viewer={member.did}
                      selected={m.uri === selected?.uri}
                      onSelect={() => setSearch({ selected: m.uri })}
                    />
                  ))}
                </Card>
              )}
            </>
          )}
        </div>
        {selected && (
          <DetailsPanel
            memory={selected}
            viewer={member.did}
            onClose={() => setSearch({ selected: undefined })}
          />
        )}
      </div>
    </div>
  );
}

// authorName names a memory's author: "You" for the viewer, else by profile
// name, handle, or DID.
function authorName(m: MemoryView, viewer: string): string {
  if (m.author.did === viewer) return "You";
  return m.author.displayName || m.author.handle || m.author.did;
}

const relative = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
const UNITS: [Intl.RelativeTimeFormatUnit, number][] = [
  ["year", 31_536_000],
  ["month", 2_592_000],
  ["day", 86_400],
  ["hour", 3600],
  ["minute", 60],
];

// formatAge is how long ago ms was, in the largest whole unit.
function formatAge(ms: number): string {
  const seconds = Math.round((ms - Date.now()) / 1000);
  for (const [unit, size] of UNITS) {
    if (Math.abs(seconds) >= size) {
      return relative.format(Math.trunc(seconds / size), unit);
    }
  }
  return relative.format(Math.min(seconds, 0), "second");
}

function MemoryRow({
  memory,
  viewer,
  selected,
  onSelect,
}: {
  memory: MemoryView;
  viewer: string;
  selected: boolean;
  onSelect: () => void;
}) {
  const preview = memory.content.replace(/\s+/g, " ").trim();
  return (
    <button
      type="button"
      onClick={onSelect}
      className={cn(
        "flex w-full flex-col gap-1 px-5 py-3 text-left hover:bg-muted/50",
        selected && "bg-muted",
      )}
    >
      <div className="flex items-baseline justify-between gap-3">
        <span className="truncate font-medium">{memoryTitle(memory)}</span>
        <span className="shrink-0 rounded-full border px-2 text-xs text-muted-foreground">
          {audienceLabel(memory.audience)}
        </span>
      </div>
      <p className="truncate text-sm text-muted-foreground">{preview}</p>
      <p className="truncate text-xs text-muted-foreground">
        {authorName(memory, viewer)} · {formatAge(memory.createdAt)}
      </p>
    </button>
  );
}

function DetailsPanel({
  memory,
  viewer,
  onClose,
}: {
  memory: MemoryView;
  viewer: string;
  onClose: () => void;
}) {
  return (
    <aside className="hidden w-96 shrink-0 flex-col gap-5 overflow-y-auto border-l p-5 lg:flex">
      <div className="flex items-start justify-between gap-2">
        <h2 className="font-semibold break-words">{memoryTitle(memory)}</h2>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="Close details"
          onClick={onClose}
        >
          <X />
        </Button>
      </div>
      <Markdown>{memory.content}</Markdown>
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2 text-sm">
        <dt className="text-muted-foreground">Who can see it</dt>
        <dd>{audienceLabel(memory.audience)}</dd>
        <dt className="text-muted-foreground">Author</dt>
        <dd className="truncate">{authorName(memory, viewer)}</dd>
        <dt className="text-muted-foreground">Saved</dt>
        <dd>{new Date(memory.createdAt).toLocaleString()}</dd>
      </dl>
      {memory.client && (
        <p className="text-xs text-muted-foreground">
          Saved by {memory.client}
        </p>
      )}
    </aside>
  );
}
