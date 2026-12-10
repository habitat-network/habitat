// The shapes pear's GET /oauth/consent returns for the requested scopes (see
// scope.Describe in internal/scope), and how the consent page groups them.

// Permission is one permission a scope grants, as indigo's auth.Permission
// serializes it.
export type Permission = {
  resource: string;
  lxm?: string[];
  aud?: string;
  spaceType?: string;
  authority?: string;
  skey?: string;
  collection?: string[];
  action?: string[];
  manage?: string[];
  accept?: string[];
  attr?: string;
};

// DescribedScope is one requested scope. An include: scope naming a
// permission set pear knows carries the set's title, detail and description
// and lists the set's permissions; an unknown set has only its NSID.
export type DescribedScope = {
  scope: string;
  resource: string;
  nsid?: string;
  title?: string;
  detail?: string;
  description?: string;
  permissions?: Permission[];
  // server and tools are those of an mcp_tool, mcp_res or mcp_prompt scope:
  // the connected app's name or "*", and the named tools (none for all).
  server?: string;
  tools?: string[];
};

// SpaceTypes are the bundled declarations of the space types the scopes name.
export type SpaceTypes = Record<
  string,
  { title?: string; collections?: string[] } | undefined
>;

// ScopeSection is one row of the consent page: a permission set, or the
// plain scopes of one kind (spaces, methods, uploads) gathered together the
// way the atproto consent screen gathers them.
export type ScopeSection = {
  key: string;
  kind: "set" | "space" | "rpc" | "blob" | "repo" | "mcp" | "other";
  title: string;
  detail?: string;
  description?: string;
  // nsid is the permission set's NSID, shown in monospace when the set
  // couldn't be resolved to a title.
  nsid?: string;
  permissions: Permission[];
  // lines are readable sentences for scopes with no permissions to list, such
  // as the mcp_* scopes.
  lines: string[];
  // scopes the section lists only as raw strings (unparsed scopes).
  raw: string[];
};

const PLAIN: Record<
  string,
  { kind: ScopeSection["kind"]; title: string; detail: string }
> = {
  space: {
    kind: "space",
    title: "Spaces",
    detail: "Read or write records in permissioned spaces.",
  },
  rpc: {
    kind: "rpc",
    title: "Authenticated calls",
    detail: "Call services on your behalf.",
  },
  blob: {
    kind: "blob",
    title: "Media uploads",
    detail: "Upload files to your account.",
  },
  repo: {
    kind: "repo",
    title: "Repository",
    detail: "Publish changes to your public data.",
  },
};

const MCP_SECTION = {
  kind: "mcp" as const,
  title: "Connected apps",
  detail: "Use the apps connected to your Habitat.",
};

function isMcpResource(resource: string): boolean {
  return (
    resource === "mcp_tool" ||
    resource === "mcp_res" ||
    resource === "mcp_prompt"
  );
}

// mcpLine reads an mcp_tool, mcp_res or mcp_prompt scope as a sentence. A
// server of "*" is every connected app.
export function mcpLine(s: DescribedScope): string {
  const any = !s.server || s.server === "*";
  const server = any ? "all connected apps" : s.server!;
  const owner = any ? "all connected apps'" : `${s.server}'s`;
  switch (s.resource) {
    case "mcp_tool": {
      const tools = s.tools?.length ? s.tools.join(", ") : "all tools";
      return any ? `Use all tools of ${server}` : `Use ${tools} of ${server}`;
    }
    case "mcp_res":
      return `Read ${owner} resources`;
    default:
      return `Use ${owner} prompts`;
  }
}

// sectionsFor groups described scopes into the consent page's sections:
// one per permission set first, then one per kind of plain scope, then any
// scopes pear couldn't parse. "atproto" (sign-in itself) and transition:
// scopes are left out; the page states sign-in on its own.
export function sectionsFor(scopes: DescribedScope[]): ScopeSection[] {
  const sets: ScopeSection[] = [];
  const plain = new Map<string, ScopeSection>();
  const other: string[] = [];

  for (const s of scopes) {
    if (s.resource === "atproto" || s.resource === "transition") continue;
    if (s.resource === "include") {
      const nsid = s.nsid ?? s.scope.replace(/^include:/, "");
      sets.push({
        key: s.scope,
        kind: "set",
        title: s.title || nsid,
        detail: s.detail || (s.title ? nsid : undefined),
        description: s.description,
        nsid: s.title ? undefined : nsid,
        permissions: s.permissions ?? [],
        lines: [],
        raw: [],
      });
      continue;
    }
    if (isMcpResource(s.resource)) {
      let section = plain.get("mcp");
      if (!section) {
        section = {
          key: "mcp",
          ...MCP_SECTION,
          permissions: [],
          lines: [],
          raw: [],
        };
        plain.set("mcp", section);
      }
      section.lines.push(mcpLine(s));
      continue;
    }
    const meta = PLAIN[s.resource];
    if (!meta) {
      other.push(s.scope);
      continue;
    }
    let section = plain.get(s.resource);
    if (!section) {
      section = {
        key: s.resource,
        ...meta,
        permissions: [],
        lines: [],
        raw: [],
      };
      plain.set(s.resource, section);
    }
    section.permissions.push(...(s.permissions ?? []));
  }

  const out = [...sets, ...plain.values()];
  if (other.length) {
    out.push({
      key: "other",
      kind: "other",
      title: "Other access",
      detail: "Scopes Habitat can't describe.",
      permissions: [],
      lines: [],
      raw: other,
    });
  }
  return out;
}

// signsIn is whether the request includes plain sign-in ("atproto").
export function signsIn(scopes: DescribedScope[]): boolean {
  return scopes.some((s) => s.resource === "atproto");
}

// fallbackDescribed stands in for a server that only sent raw scopes.
export function fallbackDescribed(scopes: string[]): DescribedScope[] {
  return scopes.map((scope) => ({
    scope,
    resource: scope === "atproto" ? "atproto" : "",
  }));
}

const ACTION_LABELS: Record<string, string> = {
  read: "Read",
  read_self: "Read own",
  create: "Create",
  update: "Update",
  delete: "Delete",
};

export function actionLabel(action: string): string {
  return ACTION_LABELS[action] ?? action;
}

// RECORD_ACTIONS are what a space: permission grants when it names none
// (proposal 0016's default).
const RECORD_ACTIONS = ["read", "create", "update", "delete"];

export function actionsOf(p: Permission): string[] {
  return p.action?.length ? p.action : RECORD_ACTIONS;
}

// authorityLabel names whose spaces a space: permission covers.
export function authorityLabel(authority?: string): string {
  if (!authority || authority === "self") return "Your own spaces";
  if (authority === "*") return "Any space";
  return authority;
}

// audienceLabel names the service an rpc: permission may call.
export function audienceLabel(aud?: string): string {
  if (!aud || aud === "*") return "any service";
  return aud;
}

// methodsByAudience gathers the rpc: permissions' methods per audience,
// sorted, like the atproto consent screen's "Call / Towards" table.
export function methodsByAudience(
  permissions: Permission[],
): [aud: string, methods: string[]][] {
  const map = new Map<string, Set<string>>();
  for (const p of permissions) {
    if (p.resource !== "rpc") continue;
    const aud = p.aud ?? "*";
    let set = map.get(aud);
    if (!set) map.set(aud, (set = new Set()));
    for (const m of p.lxm ?? []) set.add(m);
  }
  return [...map.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([aud, methods]) => [
      aud,
      methods.has("*")
        ? ["*"]
        : [...methods].sort((a, b) => a.localeCompare(b)),
    ]);
}
