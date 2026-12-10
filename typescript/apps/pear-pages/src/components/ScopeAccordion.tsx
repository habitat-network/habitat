import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
  Badge,
} from "internal/components/ui";
import {
  BadgeCheck,
  BookOpen,
  Boxes,
  CircleHelp,
  Plug,
  ImageUp,
  Users,
  type LucideIcon,
} from "lucide-react";
import {
  actionLabel,
  actionsOf,
  audienceLabel,
  authorityLabel,
  methodsByAudience,
  type Permission,
  type ScopeSection,
  type SpaceTypes,
} from "./scopes";

const ICONS: Record<ScopeSection["kind"], LucideIcon> = {
  set: Boxes,
  space: Users,
  rpc: BadgeCheck,
  blob: ImageUp,
  repo: BookOpen,
  mcp: Plug,
  other: CircleHelp,
};

// ScopeAccordion lists what an app is asking for, modeled on the atproto
// OAuth consent screen: one row per permission set, titled by the set's
// lexicon title with its detail beneath, and one row per kind of plain scope.
// Expanding a row lists the methods it may call and the space records it may
// touch, by NSID and action.
export function ScopeAccordion({
  sections,
  spaceTypes,
}: {
  sections: ScopeSection[];
  spaceTypes: SpaceTypes;
}) {
  if (!sections.length) return null;
  return (
    <Accordion multiple>
      {sections.map((section) => {
        const Icon = ICONS[section.kind];
        return (
          <AccordionItem key={section.key} value={section.key}>
            <AccordionTrigger className="items-center hover:no-underline">
              <div className="flex min-w-0 items-center gap-3">
                <Icon
                  className="size-5 shrink-0 text-muted-foreground"
                  aria-hidden
                />
                <div className="flex min-w-0 flex-col gap-0.5">
                  <span
                    className={
                      section.nsid ? "font-mono text-xs break-words" : undefined
                    }
                  >
                    {section.title}
                  </span>
                  {section.detail && (
                    <span className="text-xs font-normal text-muted-foreground">
                      {section.detail}
                    </span>
                  )}
                </div>
              </div>
            </AccordionTrigger>
            <AccordionContent className="flex flex-col gap-4 pl-12">
              <SectionBody section={section} spaceTypes={spaceTypes} />
            </AccordionContent>
          </AccordionItem>
        );
      })}
    </Accordion>
  );
}

function SectionBody({
  section,
  spaceTypes,
}: {
  section: ScopeSection;
  spaceTypes: SpaceTypes;
}) {
  const methods = methodsByAudience(section.permissions);
  const spaces = section.permissions.filter((p) => p.resource === "space");
  const blobs = section.permissions.filter((p) => p.resource === "blob");
  const repos = section.permissions.filter((p) => p.resource === "repo");
  const empty =
    !methods.length &&
    !spaces.length &&
    !blobs.length &&
    !repos.length &&
    !section.lines.length &&
    !section.raw.length;

  return (
    <>
      {section.description && (
        <div className="text-xs text-muted-foreground">
          {section.description}
        </div>
      )}
      {empty && section.kind === "set" && (
        <div className="text-xs text-muted-foreground">
          Habitat couldn't look up this permission set, so it can't list what it
          grants.
        </div>
      )}
      {methods.map(([aud, lxms]) => (
        <div key={aud} className="flex flex-col gap-1.5">
          <div className="text-xs font-medium">
            Call methods on {audienceLabel(aud)}
          </div>
          <ul className="flex flex-col gap-0.5">
            {lxms.map((m) => (
              <li key={m}>
                <Nsid value={m === "*" ? "Any method" : m} />
              </li>
            ))}
          </ul>
        </div>
      ))}
      {spaces.length > 0 && (
        <div className="flex flex-col gap-1.5">
          <div className="text-xs font-medium">Space records</div>
          <ul className="flex flex-col gap-3">
            {spaces.map((p, i) => (
              <li key={i}>
                <SpaceRow permission={p} spaceTypes={spaceTypes} />
              </li>
            ))}
          </ul>
        </div>
      )}
      {blobs.length > 0 && (
        <div className="flex flex-col gap-1.5">
          <div className="text-xs font-medium">Upload files of type</div>
          <div className="flex flex-wrap gap-1">
            {blobs
              .flatMap((p) => p.accept ?? ["*/*"])
              .map((mime) => (
                <Badge key={mime} variant="outline" className="font-mono">
                  {mime === "*/*" ? "any" : mime}
                </Badge>
              ))}
          </div>
        </div>
      )}
      {repos.length > 0 && (
        <ul className="flex flex-col gap-2">
          {repos.map((p, i) => (
            <li key={i} className="flex flex-col gap-1">
              {(p.collection ?? ["*"]).map((c) => (
                <Nsid key={c} value={c === "*" ? "Any collection" : c} />
              ))}
              <Actions actions={actionsOf(p).filter((a) => a !== "read")} />
            </li>
          ))}
        </ul>
      )}
      {section.lines.length > 0 && (
        <ul className="flex flex-col gap-0.5">
          {section.lines.map((line) => (
            <li key={line} className="text-sm">
              {line}
            </li>
          ))}
        </ul>
      )}
      {section.raw.length > 0 && (
        <ul className="flex flex-col gap-0.5">
          {section.raw.map((s) => (
            <li key={s}>
              <Nsid value={s} />
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

// SpaceRow is one space: permission: the space type (by its lexicon title
// when pear knows it), whose spaces, the record collections and the actions.
function SpaceRow({
  permission: p,
  spaceTypes,
}: {
  permission: Permission;
  spaceTypes: SpaceTypes;
}) {
  const anyType = !p.spaceType || p.spaceType === "*";
  const declared = anyType ? undefined : spaceTypes[p.spaceType!];
  const collections =
    p.collection && p.collection.length
      ? p.collection
      : (declared?.collections ?? []);
  return (
    <div className="flex flex-col gap-1">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <span className="text-sm">
          {anyType ? "Any space type" : (declared?.title ?? p.spaceType)}
        </span>
        {!anyType && declared?.title && <Nsid value={p.spaceType!} />}
      </div>
      <div className="text-xs text-muted-foreground">
        {authorityLabel(p.authority)}
        {p.skey && p.skey !== "*" ? ` · key ${p.skey}` : ""}
      </div>
      {collections.length > 0 && !collections.includes("*") && (
        <ul className="flex flex-col gap-0.5">
          {collections.map((c) => (
            <li key={c}>
              <Nsid value={c} />
            </li>
          ))}
        </ul>
      )}
      {collections.includes("*") && (
        <div className="text-xs text-muted-foreground">Any record type</div>
      )}
      <Actions actions={actionsOf(p)} />
      {p.manage && p.manage.length > 0 && (
        <Actions
          actions={p.manage}
          label={(a) => `${actionLabel(a)} spaces`}
          variant="secondary"
        />
      )}
    </div>
  );
}

function Actions({
  actions,
  label = actionLabel,
  variant = "outline",
}: {
  actions: string[];
  label?: (action: string) => string;
  variant?: "outline" | "secondary";
}) {
  if (!actions.length) return null;
  return (
    <div className="flex flex-wrap gap-1">
      {actions.map((a) => (
        <Badge key={a} variant={variant}>
          {label(a)}
        </Badge>
      ))}
    </div>
  );
}

function Nsid({ value }: { value: string }) {
  return (
    <code className="font-mono text-xs break-words text-muted-foreground">
      {value}
    </code>
  );
}
