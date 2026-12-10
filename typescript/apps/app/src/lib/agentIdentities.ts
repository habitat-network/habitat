import { useSyncExternalStore } from "react";

// Agent identities (demo, screen 3 of the wireframes): identities people sign
// agents and apps in with, each with a permission set that can scope it down
// from the person's full access. Everything here is mock data kept in this
// browser's localStorage; nothing is sent to pear yet.

export type SourceId = "gdrive" | "slack" | "jira" | "habitat";

// Access an identity has to a source, or to one item inside it.
export type Access = "read" | "write";

export const ACCESS_LABELS: Record<Access, string> = {
  read: "Read",
  write: "Read + write",
};

export interface ScopeItem {
  id: string;
  name: string;
}

export interface Source {
  id: SourceId;
  name: string;
  // Short name for summaries ("Drive (2 folders)").
  shortName: string;
  // Brand mark under /public/connectors, or null for Habitat's own logo.
  icon: string | null;
  itemKind: string;
  itemKindPlural: string;
  items: ScopeItem[];
}

export const SOURCES: Source[] = [
  {
    id: "gdrive",
    name: "Google Drive",
    shortName: "Drive",
    icon: "/connectors/google-drive.svg",
    itemKind: "folder",
    itemKindPlural: "folders",
    items: [
      { id: "clients-bluebird", name: "Clients / Bluebird" },
      { id: "sales", name: "Sales" },
      { id: "finance", name: "Finance" },
    ],
  },
  {
    id: "slack",
    name: "Slack",
    shortName: "Slack",
    icon: "/connectors/slack.svg",
    itemKind: "channel",
    itemKindPlural: "channels",
    items: [
      { id: "bluebird", name: "#bluebird" },
      { id: "sales-internal", name: "#sales-internal" },
      { id: "general", name: "#general" },
    ],
  },
  {
    id: "jira",
    name: "Jira",
    shortName: "Jira",
    icon: null,
    itemKind: "project",
    itemKindPlural: "projects",
    items: [
      { id: "BLUE", name: "BLUE · Bluebird onboarding" },
      { id: "SALES", name: "SALES · Sales ops" },
      { id: "PLAT", name: "PLAT · Platform" },
    ],
  },
  {
    id: "habitat",
    name: "Habitat context notes",
    shortName: "Habitat",
    icon: null,
    itemKind: "bucket",
    itemKindPlural: "buckets",
    items: [
      { id: "bluebird-notes", name: "Bluebird client notes" },
      { id: "platform-roadmap", name: "Platform roadmap" },
    ],
  },
];

// SourceGrant is what a custom permission set allows in one source: nothing,
// all of it at one access level, or some of its items, each with its own.
export type SourceGrant =
  | { kind: "none" }
  | { kind: "all"; access: Access }
  | { kind: "some"; items: Partial<Record<string, Access>> };

export type PermissionMode = "full" | "readonly" | "custom";

export interface PermissionSet {
  mode: PermissionMode;
  // Only read when mode is custom.
  sources: Record<SourceId, SourceGrant>;
}

export interface AgentIdentity {
  id: string;
  name: string;
  actingFor: string;
  // Agents and apps that have signed in with this identity.
  signedInFrom: string[];
  createdAt: number;
  lastUsedAt: number | null;
  permissions: PermissionSet;
}

export function emptySources(): Record<SourceId, SourceGrant> {
  return {
    gdrive: { kind: "none" },
    slack: { kind: "none" },
    jira: { kind: "none" },
    habitat: { kind: "none" },
  };
}

export function fullAccess(): PermissionSet {
  return { mode: "full", sources: emptySources() };
}

const MINUTE = 60_000;
const DAY = 24 * 60 * MINUTE;

function seed(now: number): AgentIdentity[] {
  return [
    {
      id: "arushi-sales-agent",
      name: "Arushi's Sales Agent",
      actingFor: "Arushi",
      signedInFrom: ["Claude Code"],
      createdAt: now - DAY,
      lastUsedAt: now - 9 * MINUTE,
      permissions: {
        mode: "custom",
        sources: {
          gdrive: {
            kind: "some",
            items: { "clients-bluebird": "read", sales: "read" },
          },
          slack: { kind: "some", items: { bluebird: "read" } },
          jira: { kind: "all", access: "read" },
          habitat: { kind: "some", items: { "bluebird-notes": "write" } },
        },
      },
    },
    {
      id: "arushi",
      name: "Arushi",
      actingFor: "Arushi",
      signedInFrom: ["Claude", "ChatGPT"],
      createdAt: now - 30 * DAY,
      lastUsedAt: now - 12 * MINUTE,
      permissions: fullAccess(),
    },
    {
      id: "maya",
      name: "Maya",
      actingFor: "Maya",
      signedInFrom: ["ChatGPT"],
      createdAt: now - 30 * DAY,
      lastUsedAt: now - 8 * MINUTE,
      permissions: fullAccess(),
    },
    {
      id: "sam",
      name: "Sam",
      actingFor: "Sam",
      signedInFrom: ["Claude", "ChatGPT"],
      createdAt: now - 30 * DAY,
      lastUsedAt: now - 7 * MINUTE,
      permissions: fullAccess(),
    },
    {
      id: "context-notes-app",
      name: "Context notes (app)",
      actingFor: "Arushi",
      signedInFrom: ["Demo app"],
      createdAt: now - 2 * DAY,
      lastUsedAt: now - 5 * MINUTE,
      permissions: {
        mode: "custom",
        sources: {
          ...emptySources(),
          habitat: { kind: "all", access: "read" },
        },
      },
    },
  ];
}

// The store: identities in localStorage, so the demo survives a reload.
// Bump the key's version when the shape or the seed changes.
const STORAGE_KEY = "habitat.demo.agentIdentities.v1";
const listeners = new Set<() => void>();
let cache: AgentIdentity[] | null = null;

function load(): AgentIdentity[] {
  if (cache) return cache;
  try {
    const stored = localStorage.getItem(STORAGE_KEY);
    if (stored) {
      cache = JSON.parse(stored) as AgentIdentity[];
      return cache;
    }
  } catch {
    // Unavailable storage or bad JSON: start from the seed.
  }
  cache = seed(Date.now());
  return cache;
}

function save(next: AgentIdentity[]) {
  cache = next;
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(next));
  } catch {
    // Unavailable storage: the change lasts until the page reloads.
  }
  for (const l of listeners) l();
}

function subscribe(onChange: () => void) {
  listeners.add(onChange);
  return () => listeners.delete(onChange);
}

const serverSnapshot = seed(0);

export function useAgentIdentities(): AgentIdentity[] {
  return useSyncExternalStore(subscribe, load, () => serverSnapshot);
}

export function useAgentIdentity(id: string): AgentIdentity | undefined {
  return useAgentIdentities().find((i) => i.id === id);
}

export function createAgentIdentity(
  fields: Pick<AgentIdentity, "name" | "actingFor" | "permissions">,
): AgentIdentity {
  const identity: AgentIdentity = {
    ...fields,
    id: `${slugify(fields.name)}-${Date.now().toString(36)}`,
    signedInFrom: [],
    createdAt: Date.now(),
    lastUsedAt: null,
  };
  save([identity, ...load()]);
  return identity;
}

export function updateAgentIdentity(
  id: string,
  fields: Partial<Pick<AgentIdentity, "name" | "permissions">>,
) {
  save(load().map((i) => (i.id === id ? { ...i, ...fields } : i)));
}

export function revokeAgentIdentity(id: string) {
  save(load().filter((i) => i.id !== id));
}

function slugify(s: string): string {
  return (
    s
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-|-$/g, "") || "identity"
  );
}

// summarizePermissions is the one-line description in the identities list:
// "Full access", "Read-only", or the custom set's sources, e.g.
// "Drive (2 folders) · Slack (#bluebird) · Jira".
export function summarizePermissions(p: PermissionSet): string {
  if (p.mode === "full") return "Full access";
  if (p.mode === "readonly") return "Read-only";
  const parts: string[] = [];
  let anyWrite = false;
  for (const source of SOURCES) {
    const grant = p.sources[source.id];
    if (grant.kind === "all") {
      parts.push(source.name);
      anyWrite ||= grant.access === "write";
    } else if (grant.kind === "some") {
      const picked = source.items.filter((it) => grant.items[it.id]);
      if (picked.length === 0) continue;
      anyWrite ||= picked.some((it) => grant.items[it.id] === "write");
      parts.push(
        picked.length === 1
          ? `${source.shortName} (${picked[0].name})`
          : `${source.shortName} (${picked.length} ${source.itemKindPlural})`,
      );
    }
  }
  if (parts.length === 0) return "No access";
  return `${anyWrite ? "" : "Read-only: "}${parts.join(" · ")}`;
}

export function timeAgo(ms: number | null, now = Date.now()): string {
  if (ms === null) return "Never";
  const minutes = Math.max(0, Math.round((now - ms) / MINUTE));
  if (minutes < 1) return "Just now";
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.round(minutes / 60);
  if (hours < 24) return `${hours}h ago`;
  return `${Math.round(hours / 24)}d ago`;
}
