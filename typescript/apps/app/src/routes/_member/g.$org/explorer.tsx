import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import { z } from "zod";
import {
  Badge,
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
  Button,
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  Input,
  Spinner,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "internal/components/ui";
import { CircleAlert, Database } from "lucide-react";
import { type FormEvent, type ReactNode, useState } from "react";
import {
  EmptyState,
  PageBody,
  PageHeader,
} from "@/components/shell/PageHeader";
import {
  EXPLORER_LEVELS,
  type ExplorerPath,
  formatExplorerUri,
  parseExplorerUri,
  spaceOf,
  truncate,
} from "@/lib/explorerUri";
import {
  getExplorerRecord,
  getExplorerSpace,
  listExplorerRecords,
  listExplorerSpaces,
} from "@/server/fns/explorer";

// The records explorer (dev only, see AppSidebar): the group's spaces and
// records, read straight from com.atproto.space.*. Where it is is a space
// URI in the `uri` search param, cut off at any segment:
//
//   at:space/<org>                         the group's space types
//   at:space/<org>/<type>                  the spaces of that type
//   at:space/<org>/<type>/<skey>           one space: policy and writers
//   .../<skey>/<repo>                      a writer's collections
//   .../<repo>/<collection>                its records in that collection
//   .../<collection>/<rkey>                one record
//
// Typing a partial URI into the bar goes straight to that level.

export const Route = createFileRoute("/_member/g/$org/explorer")({
  validateSearch: z.object({ uri: z.string().optional() }),
  component: ExplorerPage,
});

function ExplorerPage() {
  const { org } = Route.useParams();
  const { uri } = Route.useSearch();
  const parsed = uri ? parseExplorerUri(uri) : { path: { did: org } };
  const path: ExplorerPath | null =
    "path" in parsed && parsed.path.did === org ? parsed.path : null;

  return (
    <>
      <PageHeader
        title={
          <span className="flex items-center gap-2">
            Records explorer <Badge variant="secondary">Dev</Badge>
          </span>
        }
        description="The group's spaces and records, read from com.atproto.space"
      />
      <PageBody className="flex flex-col gap-4">
        <JumpBar key={uri ?? ""} org={org} current={path} />
        {path ? (
          <>
            <Crumbs org={org} path={path} />
            <Level org={org} path={path} />
          </>
        ) : (
          <ErrorNote>
            {"error" in parsed
              ? parsed.error
              : `${uri} isn't one of this group's spaces`}
          </ErrorNote>
        )}
      </PageBody>
    </>
  );
}

// JumpBar takes a partial space URI and goes to it. One in another group
// goes to that group's explorer, where its membership check applies.
function JumpBar({
  org,
  current,
}: {
  org: string;
  current: ExplorerPath | null;
}) {
  const navigate = useNavigate();
  const [value, setValue] = useState(current ? formatExplorerUri(current) : "");
  const [error, setError] = useState<string | null>(null);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const parsed = parseExplorerUri(value);
    if ("error" in parsed) {
      setError(parsed.error);
      return;
    }
    setError(null);
    void navigate({
      to: "/g/$org/explorer",
      params: { org: parsed.path.did },
      search: { uri: formatExplorerUri(parsed.path) },
    });
  };
  return (
    <form onSubmit={submit} className="flex flex-col gap-1">
      <div className="flex gap-2">
        <Input
          aria-label="Space URI"
          className="font-mono"
          placeholder={`at:space/${org}/<space type>/<skey>/<repo>/<collection>/<rkey>`}
          value={value}
          onChange={(e) => setValue(e.target.value)}
        />
        <Button type="submit">Go</Button>
      </div>
      {error && <p className="text-sm text-destructive">{error}</p>}
    </form>
  );
}

// ExplorerLink links to path in this group's explorer.
function ExplorerLink({
  org,
  path,
  children,
  className,
}: {
  org: string;
  path: ExplorerPath;
  children: ReactNode;
  className?: string;
}) {
  return (
    <Link
      to="/g/$org/explorer"
      params={{ org }}
      search={{ uri: formatExplorerUri(path) }}
      className={className ?? "font-mono hover:underline"}
    >
      {children}
    </Link>
  );
}

function Crumbs({ org, path }: { org: string; path: ExplorerPath }) {
  const depth = EXPLORER_LEVELS.filter((l) => path[l] !== undefined).length;
  return (
    <Breadcrumb>
      <BreadcrumbList className="font-mono text-xs">
        {EXPLORER_LEVELS.slice(0, depth).map((level, i) => {
          const label = path[level] ?? "";
          const last = i === depth - 1;
          return (
            <span key={level} className="contents">
              {i > 0 && <BreadcrumbSeparator />}
              <BreadcrumbItem>
                {last ? (
                  <BreadcrumbPage>{label}</BreadcrumbPage>
                ) : (
                  <BreadcrumbLink
                    render={
                      <Link
                        to="/g/$org/explorer"
                        params={{ org }}
                        search={{
                          uri: formatExplorerUri(truncate(path, i + 1)),
                        }}
                      />
                    }
                  >
                    {label}
                  </BreadcrumbLink>
                )}
              </BreadcrumbItem>
            </span>
          );
        })}
      </BreadcrumbList>
    </Breadcrumb>
  );
}

// Level shows the deepest segment path names.
function Level({ org, path }: { org: string; path: ExplorerPath }) {
  const space = spaceOf(path);
  if (path.spaceType === undefined) return <SpaceTypes org={org} />;
  if (space === undefined)
    return <Spaces org={org} spaceType={path.spaceType} />;
  if (path.repo === undefined)
    return <SpaceView org={org} path={path} space={space} />;
  if (path.collection === undefined)
    return <Collections org={org} path={path} space={space} repo={path.repo} />;
  if (path.rkey === undefined)
    return (
      <Records
        org={org}
        path={path}
        space={space}
        repo={path.repo}
        collection={path.collection}
      />
    );
  return (
    <RecordView
      org={org}
      space={space}
      repo={path.repo}
      collection={path.collection}
      rkey={path.rkey}
    />
  );
}

// SpaceTypes lists the types of the group's spaces, with how many of each.
function SpaceTypes({ org }: { org: string }) {
  const spaces = useQuery({
    queryKey: ["explorer", org, "spaces"],
    queryFn: () => listExplorerSpaces({ data: { org } }),
  });
  if (!spaces.data) return <Pending query={spaces} />;
  const counts = new Map<string, number>();
  for (const uri of spaces.data) {
    const type = uri.split("/")[2] ?? "";
    counts.set(type, (counts.get(type) ?? 0) + 1);
  }
  const types = [...counts].sort(([a], [b]) => a.localeCompare(b));
  if (types.length === 0)
    return <Empty>The group holds a repo in none of its spaces.</Empty>;
  return (
    <Listing
      heading="Space type"
      count="Spaces"
      rows={types.map(([type, n]) => ({
        key: type,
        cell: (
          <ExplorerLink org={org} path={{ did: org, spaceType: type }}>
            {type}
          </ExplorerLink>
        ),
        count: n,
      }))}
    />
  );
}

// Spaces lists the group's spaces of one type, by space key.
function Spaces({ org, spaceType }: { org: string; spaceType: string }) {
  const spaces = useQuery({
    queryKey: ["explorer", org, "spaces", spaceType],
    queryFn: () => listExplorerSpaces({ data: { org, spaceType } }),
  });
  if (!spaces.data) return <Pending query={spaces} />;
  const skeys = spaces.data
    .map((uri) => uri.split("/").slice(3).join("/"))
    .sort();
  if (skeys.length === 0)
    return <Empty>The group holds a repo in no space of this type.</Empty>;
  return (
    <Listing
      heading="Space key"
      rows={skeys.map((skey) => ({
        key: skey,
        cell: (
          <ExplorerLink org={org} path={{ did: org, spaceType, skey }}>
            {skey}
          </ExplorerLink>
        ),
      }))}
    />
  );
}

// SpaceView is one space: its policy and its writers.
function SpaceView({
  org,
  path,
  space,
}: {
  org: string;
  path: ExplorerPath;
  space: string;
}) {
  const info = useQuery({
    queryKey: ["explorer", org, "space", space],
    queryFn: () => getExplorerSpace({ data: { org, space } }),
  });
  if (!info.data) return <Pending query={info} />;
  const writers = info.data.writers.some((w) => w.repo === org)
    ? info.data.writers
    : [{ repo: org, removed: false, spaceRev: "" }, ...info.data.writers];
  return (
    <div className="flex flex-col gap-4">
      <section className="flex flex-col gap-2">
        <h2 className="text-sm font-medium">Writers</h2>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Repo</TableHead>
              <TableHead>Space rev</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {writers.map((w) => (
              <TableRow key={w.repo}>
                <TableCell>
                  <ExplorerLink org={org} path={{ ...path, repo: w.repo }}>
                    {w.repo}
                  </ExplorerLink>
                  {w.repo === org && (
                    <Badge variant="outline" className="ml-2">
                      group
                    </Badge>
                  )}
                  {w.removed && (
                    <Badge variant="destructive" className="ml-2">
                      removed
                    </Badge>
                  )}
                </TableCell>
                <TableCell className="font-mono text-xs text-muted-foreground">
                  {w.spaceRev}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </section>
      <section className="flex flex-col gap-2">
        <h2 className="text-sm font-medium">Policy</h2>
        <Json value={info.data.policy} label="Space policy" />
      </section>
    </div>
  );
}

// useRecordPages pages through a repo's records in a space, in one
// collection or all of them.
function useRecordPages(
  org: string,
  space: string,
  repo: string,
  collection?: string,
) {
  return useInfiniteQuery({
    queryKey: ["explorer", org, "records", space, repo, collection ?? null],
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      listExplorerRecords({
        data: { org, space, repo, collection, cursor: pageParam },
      }),
    getNextPageParam: (last) => last.cursor ?? undefined,
  });
}

// Collections lists the collections a writer has records in, from the
// pages of its records loaded so far.
function Collections({
  org,
  path,
  space,
  repo,
}: {
  org: string;
  path: ExplorerPath;
  space: string;
  repo: string;
}) {
  const pages = useRecordPages(org, space, repo);
  if (!pages.data) return <Pending query={pages} />;
  const counts = new Map<string, number>();
  for (const r of pages.data.pages.flatMap((p) => p.records)) {
    counts.set(r.collection, (counts.get(r.collection) ?? 0) + 1);
  }
  const collections = [...counts].sort(([a], [b]) => a.localeCompare(b));
  return (
    <div className="flex flex-col gap-2">
      {collections.length === 0 ? (
        <Empty>This repo has no records in the space.</Empty>
      ) : (
        <Listing
          heading="Collection"
          count={pages.hasNextPage ? "Records (so far)" : "Records"}
          rows={collections.map(([collection, n]) => ({
            key: collection,
            cell: (
              <ExplorerLink org={org} path={{ ...path, collection }}>
                {collection}
              </ExplorerLink>
            ),
            count: n,
          }))}
        />
      )}
      <MorePages pages={pages} />
    </div>
  );
}

// Records lists a writer's records in one collection.
function Records({
  org,
  path,
  space,
  repo,
  collection,
}: {
  org: string;
  path: ExplorerPath;
  space: string;
  repo: string;
  collection: string;
}) {
  const pages = useRecordPages(org, space, repo, collection);
  if (!pages.data) return <Pending query={pages} />;
  const records = pages.data.pages.flatMap((p) => p.records);
  return (
    <div className="flex flex-col gap-2">
      {records.length === 0 ? (
        <Empty>No records in this collection.</Empty>
      ) : (
        <Table className="table-fixed">
          <TableHeader>
            <TableRow>
              <TableHead className="w-56">Record key</TableHead>
              <TableHead>Value</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {records.map((r) => (
              <TableRow key={r.rkey}>
                <TableCell className="truncate">
                  <ExplorerLink org={org} path={{ ...path, rkey: r.rkey }}>
                    {r.rkey}
                  </ExplorerLink>
                </TableCell>
                <TableCell className="truncate font-mono text-xs text-muted-foreground">
                  {oneLine(r.json)}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      <MorePages pages={pages} />
    </div>
  );
}

// RecordView is one record's value.
function RecordView({
  org,
  space,
  repo,
  collection,
  rkey,
}: {
  org: string;
  space: string;
  repo: string;
  collection: string;
  rkey: string;
}) {
  const record = useQuery({
    queryKey: ["explorer", org, "record", space, repo, collection, rkey],
    queryFn: () =>
      getExplorerRecord({ data: { org, space, repo, collection, rkey } }),
  });
  if (record.data === undefined) return <Pending query={record} />;
  if (record.data === null) return <Empty>No record at this URI.</Empty>;
  return (
    <div className="flex flex-col gap-2">
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
        <dt className="text-muted-foreground">URI</dt>
        <dd className="font-mono text-xs break-all">{record.data.uri}</dd>
        <dt className="text-muted-foreground">CID</dt>
        <dd className="font-mono text-xs break-all">{record.data.cid}</dd>
      </dl>
      <Json value={record.data.json} label="Record value" />
    </div>
  );
}

function Listing({
  heading,
  count,
  rows,
}: {
  heading: string;
  count?: string;
  rows: { key: string; cell: ReactNode; count?: number }[];
}) {
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{heading}</TableHead>
          {count && <TableHead className="w-40 text-right">{count}</TableHead>}
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((r) => (
          <TableRow key={r.key}>
            <TableCell>{r.cell}</TableCell>
            {count && (
              <TableCell className="text-right tabular-nums">
                {r.count}
              </TableCell>
            )}
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

function MorePages({
  pages,
}: {
  pages: {
    hasNextPage: boolean;
    isFetchingNextPage: boolean;
    fetchNextPage: () => unknown;
  };
}) {
  if (!pages.hasNextPage) return null;
  return (
    <Button
      variant="outline"
      className="self-start"
      disabled={pages.isFetchingNextPage}
      onClick={() => void pages.fetchNextPage()}
    >
      {pages.isFetchingNextPage && <Spinner />}
      Load more
    </Button>
  );
}

function Json({ value, label }: { value: string; label: string }) {
  return (
    <CodeBlock size="sm">
      <CodeBlockActions>
        <CodeBlockCopyButton value={value} />
      </CodeBlockActions>
      <CodeBlockContent aria-label={label} wrap>
        {value}
      </CodeBlockContent>
    </CodeBlock>
  );
}

// Pending is a read still loading, or the reason it failed.
function Pending({ query }: { query: { error: Error | null } }) {
  if (query.error) return <ErrorNote>{query.error.message}</ErrorNote>;
  return (
    <div className="flex justify-center py-12">
      <Spinner />
    </div>
  );
}

function ErrorNote({ children }: { children: ReactNode }) {
  return (
    <div className="flex items-start gap-2 rounded-lg border border-destructive/30 p-3 text-sm text-destructive">
      <CircleAlert className="mt-0.5 size-4 shrink-0" />
      <span className="break-all">{children}</span>
    </div>
  );
}

function Empty({ children }: { children: ReactNode }) {
  return <EmptyState icon={<Database />} title={String(children)} />;
}

const oneLine = (json: string) => json.replace(/\s*\n\s*/g, " ");
