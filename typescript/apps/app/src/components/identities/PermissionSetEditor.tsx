import { HabitatLogo } from "internal";
import {
  Checkbox,
  RadioGroup,
  RadioGroupItem,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "internal/components/ui";
import { ChevronRight, SquareKanban } from "lucide-react";
import { useState } from "react";
import { cn } from "@/lib/cn";
import {
  ACCESS_LABELS,
  type Access,
  type PermissionMode,
  type PermissionSet,
  type Source,
  type SourceGrant,
  SOURCES,
} from "@/lib/agentIdentities";

// PermissionSetEditor scopes an identity down from the person's full access
// (wireframe 3B-1): full access, read-only, or a custom set picked as one
// tree, with sources at the top and the folders, channels, projects or
// buckets inside each below.
export function PermissionSetEditor({
  value,
  onChange,
  actingFor,
}: {
  value: PermissionSet;
  onChange: (next: PermissionSet) => void;
  actingFor: string;
}) {
  const modes: { mode: PermissionMode; title: string; description: string }[] =
    [
      {
        mode: "full",
        title: "Full access",
        description: `Everything ${actingFor} can see`,
      },
      {
        mode: "readonly",
        title: "Read-only",
        description: `Everything ${actingFor} can see, no writes`,
      },
      {
        mode: "custom",
        title: "Custom",
        description: "Pick sources and boundaries",
      },
    ];
  return (
    <div className="flex flex-col gap-4">
      <RadioGroup
        value={value.mode}
        onValueChange={(mode) =>
          onChange({ ...value, mode: mode as PermissionMode })
        }
        className="grid-cols-1 sm:grid-cols-3"
      >
        {modes.map((m) => (
          // A plain label: the design system's FieldLabel must sit inside a
          // Field, so it can't wrap one as a choice card.
          <label
            key={m.mode}
            className="flex cursor-pointer items-start gap-3 rounded-xl border p-4 has-data-checked:border-primary has-data-checked:bg-primary/5"
          >
            <RadioGroupItem value={m.mode} className="mt-0.5" />
            <span className="flex flex-col gap-0.5">
              <span className="text-sm font-medium">{m.title}</span>
              <span className="text-xs text-muted-foreground">
                {m.description}
              </span>
            </span>
          </label>
        ))}
      </RadioGroup>
      {value.mode === "custom" && (
        <AccessTree
          sources={value.sources}
          onChange={(sources) => onChange({ ...value, sources })}
        />
      )}
      <p className="rounded-lg bg-muted px-3 py-2.5 text-xs text-muted-foreground">
        Can never go beyond {actingFor}'s own access in each source. If{" "}
        {actingFor} loses access to a folder or channel, so does this identity.
      </p>
    </div>
  );
}

function AccessTree({
  sources,
  onChange,
}: {
  sources: PermissionSet["sources"];
  onChange: (next: PermissionSet["sources"]) => void;
}) {
  return (
    <div className="overflow-hidden rounded-lg border text-sm [&>div:last-child]:border-b-0">
      <div className="flex items-center gap-2 border-b px-3 py-2 text-xs text-muted-foreground">
        <span className="flex-1">Source / what is in scope</span>
        <span className="w-40">Access</span>
      </div>
      {SOURCES.map((source) => (
        <SourceRows
          key={source.id}
          source={source}
          grant={sources[source.id]}
          onChange={(grant) => onChange({ ...sources, [source.id]: grant })}
        />
      ))}
    </div>
  );
}

// A source's own row, and when open, a row for each item inside it.
function SourceRows({
  source,
  grant,
  onChange,
}: {
  source: Source;
  grant: SourceGrant;
  onChange: (next: SourceGrant) => void;
}) {
  const [open, setOpen] = useState(grant.kind === "some");
  const enabled = grant.kind !== "none";

  // The source row's access: all of it at one level, or some items.
  const sourceAccessItems = [
    { value: "all:read", label: "All · Read" },
    { value: "all:write", label: "All · Read + write" },
    { value: "some", label: `Some ${source.itemKindPlural}` },
  ];
  const sourceAccess =
    grant.kind === "all" ? `all:${grant.access}` : grant.kind;

  const setSourceAccess = (v: string) => {
    if (v === "some") {
      // Start from what "all" allowed, so switching doesn't drop anything.
      const access = grant.kind === "all" ? grant.access : "read";
      onChange({
        kind: "some",
        items: Object.fromEntries(source.items.map((it) => [it.id, access])),
      });
      setOpen(true);
    } else {
      onChange({ kind: "all", access: v.split(":")[1] as Access });
    }
  };

  return (
    <>
      <div className="flex min-h-11 items-center gap-2 border-b bg-muted/50 px-3 py-1.5">
        <button
          type="button"
          aria-label={
            open ? `Collapse ${source.name}` : `Expand ${source.name}`
          }
          aria-expanded={open}
          onClick={() => setOpen(!open)}
          className="flex size-5 items-center justify-center rounded text-muted-foreground hover:bg-muted"
        >
          <ChevronRight
            className={cn("size-3.5 transition-transform", open && "rotate-90")}
          />
        </button>
        <Checkbox
          id={`src-${source.id}`}
          checked={enabled}
          onCheckedChange={(checked) =>
            onChange(
              checked ? { kind: "all", access: "read" } : { kind: "none" },
            )
          }
        />
        <label
          htmlFor={`src-${source.id}`}
          className="flex items-center gap-2 font-medium"
        >
          <SourceIcon source={source} />
          {source.name}
        </label>
        <Tag>source</Tag>
        <span className="flex-1" />
        <div className="w-40">
          {enabled ? (
            <Select
              items={sourceAccessItems}
              value={sourceAccess}
              onValueChange={(v) => setSourceAccess(v as string)}
            >
              <SelectTrigger size="sm" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {sourceAccessItems.map((it) => (
                  <SelectItem key={it.value} value={it.value}>
                    {it.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : (
            <span className="text-muted-foreground">No access</span>
          )}
        </div>
      </div>
      {open &&
        source.items.map((item) => (
          <ItemRow
            key={item.id}
            source={source}
            itemId={item.id}
            name={item.name}
            grant={grant}
            onChange={onChange}
          />
        ))}
    </>
  );
}

function ItemRow({
  source,
  itemId,
  name,
  grant,
  onChange,
}: {
  source: Source;
  itemId: string;
  name: string;
  grant: SourceGrant;
  onChange: (next: SourceGrant) => void;
}) {
  // Under "all", every item is in at the source's level; ticking one off
  // switches the source to "some" with the rest kept.
  const access: Access | undefined =
    grant.kind === "all"
      ? grant.access
      : grant.kind === "some"
        ? grant.items[itemId]
        : undefined;
  const id = `item-${source.id}-${itemId}`;

  const setItem = (next: Access | undefined) => {
    const items =
      grant.kind === "some"
        ? { ...grant.items }
        : grant.kind === "all"
          ? Object.fromEntries(source.items.map((it) => [it.id, grant.access]))
          : {};
    if (next) items[itemId] = next;
    else delete items[itemId];
    onChange({ kind: "some", items });
  };

  const accessItems = [
    { value: "read", label: ACCESS_LABELS.read },
    { value: "write", label: ACCESS_LABELS.write },
  ];
  return (
    <div className="flex min-h-11 items-center gap-2 border-b py-1.5 pr-3 pl-10">
      <Checkbox
        id={id}
        checked={!!access}
        onCheckedChange={(checked) => setItem(checked ? "read" : undefined)}
      />
      <label htmlFor={id}>{name}</label>
      <Tag>{source.itemKind}</Tag>
      <span className="flex-1" />
      <div className="w-40">
        {access ? (
          <Select
            items={accessItems}
            value={access}
            onValueChange={(v) => setItem(v as Access)}
          >
            <SelectTrigger size="sm" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {accessItems.map((it) => (
                <SelectItem key={it.value} value={it.value}>
                  {it.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        ) : (
          <span className="text-muted-foreground">—</span>
        )}
      </div>
    </div>
  );
}

function Tag({ children }: { children: string }) {
  return (
    <span className="rounded bg-muted px-1.5 py-px text-[10px] text-muted-foreground">
      {children}
    </span>
  );
}

export function SourceIcon({ source }: { source: Source }) {
  if (source.icon) return <img src={source.icon} alt="" className="size-4" />;
  if (source.id === "habitat")
    return (
      <span aria-hidden className="flex">
        <HabitatLogo size={16} />
      </span>
    );
  return <SquareKanban className="size-4 text-blue-600" />;
}
