import { PERMISSION_SETS, type LexPermission } from "./declarations";
import { permissionError } from "./permissions";

// Plain-language readings of org.atgrp role permissions, for role editors.
// A role's permissions are OAuth scope strings; these say what each one lets
// the role do when acting as the group, and what it expands to.

const MCP_METHODS = [
  "network.habitat.mcp.addServer",
  "network.habitat.mcp.updateServer",
  "network.habitat.mcp.removeServer",
];
const CLIENT_METHODS = [
  "network.habitat.credential.listClients",
  "network.habitat.credential.deleteClient",
];
const SETTINGS_METHODS = [
  "network.habitat.llm.addConnection",
  "network.habitat.llm.updateConnection",
  "network.habitat.llm.removeConnection",
  "network.habitat.search.listCollections",
  "network.habitat.search.addCollection",
  "network.habitat.search.removeCollection",
];

const rpcScope = (methods: string[]) =>
  `rpc?aud=*&${methods.map((m) => `lxm=${m}`).join("&")}`;

export interface PermissionPreset {
  scope: string;
  title: string;
  detail: string;
}

const MCP_PRESET: PermissionPreset = {
  scope: rpcScope(MCP_METHODS),
  title: "MCP servers",
  detail: "Add, change, and remove the group's MCP servers.",
};
const SETTINGS_PRESET: PermissionPreset = {
  scope: rpcScope(SETTINGS_METHODS),
  title: "AI and search settings",
  detail: "Manage the group's model connections and search collections.",
};

const CLIENT_PRESET: PermissionPreset = {
  scope: rpcScope(CLIENT_METHODS),
  title: "Connector clients",
  detail: "See and remove the group's own OAuth clients for connectors.",
};

// PERMISSION_PRESETS are the permissions a role editor offers to add: the
// standard Atmosphere Groups permission sets (titled as their lexicons title
// them) and the grants pear gives admins. Moderation isn't offered: Habitat
// doesn't moderate.
export const PERMISSION_PRESETS: PermissionPreset[] = [
  {
    scope: "include:org.atgrp.authManageBasic",
    title: "Group profile",
    detail: "Edit the group's profile and rules.",
  },
  {
    scope: "include:org.atgrp.authManageMembers",
    title: "Group members",
    detail: "Manage the group's members, their roles, and invites.",
  },
  {
    scope: "include:org.atgrp.authManageAdmin",
    title: "Group administration",
    detail:
      "Manage everything in the group's info and member list, including its roles and what each role can do.",
  },
  {
    scope: "space:*?collection=*&manage=create&manage=update&manage=delete",
    title: "All group spaces",
    detail:
      "Read and write every record in every group space, and create, change, and delete spaces.",
  },
  MCP_PRESET,
  SETTINGS_PRESET,
  CLIENT_PRESET,
];

// RPC method groups with a name, for describing rpc: scopes that hold
// several of them at once (as pear's admin role does).
const METHOD_GROUPS = [
  { methods: MCP_METHODS, preset: MCP_PRESET },
  { methods: SETTINGS_METHODS, preset: SETTINGS_PRESET },
  { methods: CLIENT_METHODS, preset: CLIENT_PRESET },
];

interface ParsedScope {
  kind: string;
  name: string;
  params: URLSearchParams;
}

function parse(scope: string): ParsedScope {
  const q = scope.indexOf("?");
  const head = q < 0 ? scope : scope.slice(0, q);
  const colon = head.indexOf(":");
  return {
    kind: colon < 0 ? head : head.slice(0, colon),
    name: decodeURIComponent(colon < 0 ? "" : head.slice(colon + 1)),
    params: new URLSearchParams(q < 0 ? "" : scope.slice(q + 1)),
  };
}

// canonical is scope with its parameters sorted and decoded, so scopes that
// differ only in order or escaping compare equal.
function canonical(scope: string): string {
  const { kind, name, params } = parse(scope);
  const pairs = [...params].map(([k, v]) => `${k}=${v}`).sort();
  return `${kind}:${name}?${pairs.join("&")}`;
}

// sameScope reports whether two permission strings grant the same thing as
// written (not whether one covers the other).
export function sameScope(a: string, b: string): boolean {
  return a === b || canonical(a) === canonical(b);
}

export interface PermissionDescription {
  title: string;
  detail: string;
  // The scopes a permission set expands to; empty for any other permission.
  expandsTo: string[];
  // Why pear can't use this permission, if it can't.
  error: string | null;
}

// lexPermissionScope writes one permission-set entry as a scope string.
export function lexPermissionScope(p: LexPermission): string {
  const params: string[] = [];
  const add = (key: string, values: string[] | string | undefined) => {
    for (const v of [values ?? []].flat()) params.push(`${key}=${v}`);
  };
  if (p.resource === "rpc") {
    add("aud", p.aud);
    add("lxm", p.lxm);
    return `rpc?${params.join("&")}`;
  }
  add("authority", p.authority);
  add("skey", p.skey);
  add("collection", p.collection);
  add("action", p.action);
  add("manage", p.manage);
  const head = `${p.resource}:${p.spaceType ?? ""}`;
  return params.length > 0 ? `${head}?${params.join("&")}` : head;
}

const listJoin = (items: string[]) =>
  items.length <= 1
    ? (items[0] ?? "")
    : `${items.slice(0, -1).join(", ")} and ${items[items.length - 1]}`;

const capitalize = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

function describeSpace(name: string, params: URLSearchParams) {
  const authority = params.get("authority");
  const collections = params.getAll("collection");
  const actions = params.getAll("action");
  const manage = params.getAll("manage");
  const where = name === "*" ? "every group space" : `${name} spaces`;
  const owner =
    !authority || authority === "self"
      ? ""
      : authority === "*"
        ? " owned by anyone"
        : ` owned by ${authority}`;
  const what =
    collections.length === 0
      ? "records"
      : collections.includes("*")
        ? "any record"
        : `${listJoin(collections)} records`;
  const verbs = (
    actions.length > 0 ? actions : ["read", "create", "update", "delete"]
  ).map((a) => (a === "read_self" ? "read their own" : a));
  const parts = [`${listJoin(verbs)} ${what} in ${where}${owner}`];
  if (manage.length > 0)
    parts.push(`${listJoin(manage)} the spaces themselves`);
  return {
    title: name === "*" ? "All group spaces" : `${name} spaces`,
    detail: `${capitalize(parts.join(", and "))}.`,
  };
}

function describeRpc(name: string, params: URLSearchParams) {
  const methods = name ? [name] : params.getAll("lxm");
  const aud = params.get("aud");
  const where = aud && aud !== "*" ? ` on ${aud}` : "";
  const named = METHOD_GROUPS.filter((g) =>
    g.methods.every((m) => methods.includes(m)),
  );
  const rest = methods.filter((m) => !named.some((g) => g.methods.includes(m)));
  if (named.length > 0 && rest.length === 0) {
    return {
      title: named.map((g) => g.preset.title).join(", "),
      detail: named.map((g) => g.preset.detail).join(" "),
    };
  }
  return {
    title:
      methods.length === 1
        ? `Call ${methods[0]}`
        : `Call ${methods.length} methods`,
    detail: `Call ${listJoin(methods)} as the group${where}.`,
  };
}

// describePermission says what a role permission grants.
export function describePermission(scope: string): PermissionDescription {
  const error = permissionError(scope);
  const preset = PERMISSION_PRESETS.find((p) => sameScope(p.scope, scope));
  const { kind, name, params } = parse(scope);
  const expandsTo =
    kind === "include"
      ? (PERMISSION_SETS[name] ?? []).map(lexPermissionScope)
      : [];
  if (preset) return { ...preset, expandsTo, error };
  if (error) {
    return {
      title: "Unrecognized permission",
      detail: "Habitat can't read this permission, so it grants nothing.",
      expandsTo,
      error,
    };
  }
  switch (kind) {
    case "include":
      return {
        title: name,
        detail: "A permission set.",
        expandsTo,
        error,
      };
    case "space":
      return { ...describeSpace(name, params), expandsTo, error };
    default:
      return { ...describeRpc(name, params), expandsTo, error };
  }
}
