import {
  queryOptions,
  useInfiniteQuery,
  useQueries,
  useQuery,
} from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { UserAvatar } from "internal";
import {
  AvatarGroup,
  AvatarGroupCount,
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
import { CircleAlert, Database, Globe, Lock, Plus } from "lucide-react";
import { type FormEvent, type ReactNode, useState } from "react";
import { EmptyState } from "@/components/shell/PageHeader";
import {
  EXPLORER_LEVELS,
  type ExplorerPath,
  formatExplorerUri,
  parseExplorerUri,
  truncate,
} from "@/lib/explorerUri";
import { explorerLink } from "@/lib/explorerLinks";
import { useProfiles } from "@/hooks/useProfiles";
import {
  type ExplorerSpacePolicy,
  type PolicySummary,
  getExplorerRecord,
  getExplorerSpace,
  getExplorerSpacePolicy,
  listExplorerRecords,
  listExplorerSpaces,
} from "@/server/fns/explorer";

// The records explorer's parts (dev only, see AppSidebar): the address
// bar and breadcrumbs its layout route shows above every level, and each
// level's listing. Every read is made as the signed-in member, so it shows
// only what they may read (see server/fns/explorer.ts).

// JumpBar takes a partial space URI and goes to it. One in another group
// goes to that group's explorer, where its membership check applies.
export function JumpBar({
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
    void navigate(explorerLink(parsed.path.did, parsed.path));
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
      {...explorerLink(org, path)}
      className={className ?? "font-mono hover:underline"}
    >
      {children}
    </Link>
  );
}

export function Crumbs({ org, path }: { org: string; path: ExplorerPath }) {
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
                      <Link {...explorerLink(org, truncate(path, i + 1))} />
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

// SpaceTypes lists the types of the group's spaces, with how many of each.
export function SpaceTypes({ org }: { org: string }) {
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
    return <Empty>You hold a repo in none of this group's spaces.</Empty>;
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

// spacePolicyQuery is a space's policy, read as the member: shared by the
// space list's column and the space page.
const spacePolicyQuery = (org: string, space: string) =>
  queryOptions({
    queryKey: ["explorer", org, "policy", space],
    queryFn: () => getExplorerSpacePolicy({ data: { org, space } }),
  });

// Spaces lists the group's spaces of one type, by space key, with each
// one's policy (fetched for every row as soon as the list loads).
export function Spaces({ org, spaceType }: { org: string; spaceType: string }) {
  const spaces = useQuery({
    queryKey: ["explorer", org, "spaces", spaceType],
    queryFn: () => listExplorerSpaces({ data: { org, spaceType } }),
  });
  const uris = [...(spaces.data ?? [])].sort();
  const policies = useQueries({
    queries: uris.map((uri) => spacePolicyQuery(org, uri)),
  });
  if (!spaces.data) return <Pending query={spaces} />;
  if (uris.length === 0)
    return <Empty>You hold a repo in no space of this type.</Empty>;
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Space key</TableHead>
          <TableHead>Policy</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {uris.map((uri, i) => {
          const skey = uri.split("/").slice(3).join("/");
          const policy = policies[i];
          return (
            <TableRow key={uri}>
              <TableCell>
                <ExplorerLink org={org} path={{ did: org, spaceType, skey }}>
                  {skey}
                </ExplorerLink>
              </TableCell>
              <TableCell>
                {policy?.data !== undefined ? (
                  <PolicyCell org={org} policy={policy.data} />
                ) : policy?.error ? (
                  <span
                    className="text-xs text-destructive"
                    title={policy.error.message}
                  >
                    Couldn't read
                  </span>
                ) : (
                  <Spinner />
                )}
              </TableCell>
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

// PolicyCell sums up who a space's policy lets in: a lock for a personal
// space, the members of a memberspace, the roles granted in a group space,
// and the people related to a relationspace (more may reach it through
// linked spaces).
function PolicyCell({
  org,
  policy,
}: {
  org: string;
  policy: ExplorerSpacePolicy | null;
}) {
  if (!policy)
    return <span className="text-xs text-muted-foreground">Not visible</span>;
  return (
    <div className="flex items-center gap-2" title={policy.type}>
      <PolicySummaryView org={org} summary={policy.summary} />
    </div>
  );
}

function PolicySummaryView({
  org,
  summary,
}: {
  org: string;
  summary: PolicySummary;
}) {
  switch (summary.kind) {
    case "personal":
      return (
        <span className="flex items-center gap-1 text-xs text-muted-foreground">
          <Lock className="size-4" aria-label="Personal space" />
          Personal
        </span>
      );
    case "member":
      return (
        <>
          {summary.publicRead && <PublicBadge />}
          {summary.people ? (
            <People org={org} dids={summary.people} />
          ) : (
            <span className="text-xs text-muted-foreground">
              Members not visible
            </span>
          )}
        </>
      );
    case "roles":
      return (
        <div className="flex flex-wrap items-center gap-1">
          {summary.publicRead && <PublicBadge />}
          {summary.roles.length === 0 && !summary.publicRead && (
            <span className="text-xs text-muted-foreground">No roles</span>
          )}
          {summary.roles.map((r) => (
            <Badge
              key={r.role}
              variant="secondary"
              title={[r.read && "read", r.write && "write", ...r.permissions]
                .filter(Boolean)
                .join("\n")}
            >
              {r.role}
              <span className="text-muted-foreground">
                {[r.read && "r", r.write && "w"].filter(Boolean).join("")}
                {r.permissions.length > 0 && ` +${r.permissions.length}`}
              </span>
            </Badge>
          ))}
        </div>
      );
    case "relation":
      return summary.people ? (
        <People
          org={org}
          dids={summary.people}
          more={
            summary.linkedSpaces > 0
              ? `Also people with a role in ${summary.linkedSpaces} linked space${summary.linkedSpaces === 1 ? "" : "s"}`
              : "There may be more, through linked spaces"
          }
        />
      ) : (
        <span className="text-xs text-muted-foreground">
          Relations not visible
        </span>
      );
    case "managed":
      return (
        <span className="font-mono text-xs text-muted-foreground">
          Managed by {summary.managingApp}
        </span>
      );
    case "other":
      return null;
  }
}

function PublicBadge() {
  return (
    <Badge variant="outline">
      <Globe />
      Public
    </Badge>
  );
}

// How many avatars People shows before the rest become a count.
const SHOWN_PEOPLE = 5;

// People is an avatar stack of dids. more, when set, ends it with a plus
// that says there may be others it doesn't name.
function People({
  org,
  dids,
  more,
}: {
  org: string;
  dids: string[];
  more?: string;
}) {
  const shown = dids.slice(0, SHOWN_PEOPLE);
  const actor = useProfiles(org, shown);
  const hidden = dids.length - shown.length;
  if (dids.length === 0 && !more)
    return <span className="text-xs text-muted-foreground">Nobody</span>;
  return (
    <AvatarGroup>
      {shown.map((did) => (
        <UserAvatar key={did} actor={actor(did)} size="sm" />
      ))}
      {hidden > 0 && (
        <AvatarGroupCount
          className="text-xs"
          title={`${hidden} more`}
        >{`+${hidden}`}</AvatarGroupCount>
      )}
      {hidden === 0 && more && (
        <AvatarGroupCount title={more} aria-label={more}>
          <Plus />
        </AvatarGroupCount>
      )}
    </AvatarGroup>
  );
}

// SpacePolicy is the space's policy object, with its summary.
function SpacePolicy({ org, space }: { org: string; space: string }) {
  const policy = useQuery(spacePolicyQuery(org, space));
  if (policy.data === undefined) return <Pending query={policy} />;
  if (policy.data === null)
    return (
      <p className="text-sm text-muted-foreground">
        You can't read this space's policy: getSpace refused and the authority
        doesn't publish it in the space.
      </p>
    );
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <Badge variant="outline" className="font-mono">
          {policy.data.type}
        </Badge>
        <PolicyCell org={org} policy={policy.data} />
        <span className="text-xs text-muted-foreground">
          {policy.data.source === "getSpace"
            ? "from getSpace"
            : "published copy (com.atproto.space.policy/self)"}
        </span>
      </div>
      <Json value={policy.data.json} label="Space policy" />
    </div>
  );
}

// SpaceView is one space: its policy and its writers.
export function SpaceView({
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
  const writers = info.data?.writers;
  return (
    <div className="flex flex-col gap-4">
      <section className="flex flex-col gap-2">
        <h2 className="text-sm font-medium">Policy</h2>
        <SpacePolicy org={org} space={space} />
      </section>
      <section className="flex flex-col gap-2">
        <h2 className="text-sm font-medium">Writers</h2>
        {!writers ? (
          <Pending query={info} />
        ) : (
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
        )}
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
export function Collections({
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
export function Records({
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
export function RecordView({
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

export function ErrorNote({ children }: { children: ReactNode }) {
  return (
    <div
      className="flex items-start gap-2 rounded-lg border border-destructive/30 p-3 text-sm text-destructive"
      data-testid="error-note"
    >
      <CircleAlert className="mt-0.5 size-4 shrink-0" />
      <span className="break-all">{children}</span>
    </div>
  );
}

function Empty({ children }: { children: ReactNode }) {
  return <EmptyState icon={<Database />} title={String(children)} />;
}

const oneLine = (json: string) => json.replace(/\s*\n\s*/g, " ");
