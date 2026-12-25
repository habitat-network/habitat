// The connectors the app hosts, and the scopes each needs.
//
// Each connector is an OAuth client of its own at pear, with a session of its
// own for each group it runs in: an admin sets it up (./setup.ts). The session
// asks only for what that connector uses (connectorClientScope), its source's
// credentials among it (credential:<provider>?action=...): it reaches its
// source only through pear's credential proxy. Pear narrows the scopes to what
// the admin's roles may grant, and lets them pick or connect the connection at
// consent, so the session that comes back can hold less than was asked for.
// The app reads the granted scope to tell whether the connector can run
// (coversAll).
//
// Which connectors a deployment runs is configuration (APP_CONNECTORS):
// pear refuses a sign-in that names a provider it doesn't offer, and the
// reference connector's fake source exists only in the e2e test bed.

export type ConnectorId =
  "slack" | "github" | "drive" | "notion" | "gong" | "salesforce" | "reference";

// Action is a credential action a connector uses: proxy calls to the
// source, verify the source's webhooks.
export type Action = "proxy" | "verify" | "token";

export interface ConnectorSpec {
  readonly id: ConnectorId;
  readonly name: string;
  // provider is pear's credential provider ID, a domain.
  readonly provider: string;
  readonly actions: readonly Action[];
  // memberConnections: the connector reads with the members' own
  // connections they shared with the org's connectors (listUsable's
  // connections with a member), not one org connection. It runs once an
  // admin set it up, with however many members shared.
  readonly memberConnections?: boolean;
  // relations: the connector sets who is related to the group's spaces, so
  // it asks for the relationship methods.
  readonly relations?: boolean;
}

export const ALL_CONNECTORS: readonly ConnectorSpec[] = [
  {
    id: "slack",
    name: "Slack",
    provider: "slack.com",
    actions: ["proxy", "verify"],
  },
  {
    id: "github",
    name: "GitHub",
    provider: "github.com",
    actions: ["proxy", "verify"],
    relations: true,
  },
  {
    id: "drive",
    name: "Google Drive",
    provider: "drive.google.com",
    // Drive's changes are polled: no webhooks to verify.
    actions: ["proxy"],
    relations: true,
  },
  {
    id: "notion",
    name: "Notion",
    provider: "notion.com",
    // Polled with each member's shared connection: proxy only, which is
    // all pear lets an app do with a member's connection.
    actions: ["proxy"],
    memberConnections: true,
    relations: true,
  },
  {
    id: "gong",
    name: "Gong",
    provider: "gong.io",
    // Polled: Gong sends the app no webhooks to verify.
    actions: ["proxy"],
    relations: true,
  },
  {
    id: "salesforce",
    name: "Salesforce",
    provider: "salesforce.com",
    // Polled with each member's shared connection, as Notion.
    actions: ["proxy"],
    memberConnections: true,
  },
  {
    id: "reference",
    name: "Reference chat",
    provider: "fakechat.test",
    actions: ["proxy", "verify"],
  },
];

export function connectorSpec(id: ConnectorId): ConnectorSpec {
  const spec = ALL_CONNECTORS.find((c) => c.id === id);
  if (!spec) throw new Error(`unknown connector ${id}`);
  return spec;
}

// enabledConnectors is the connectors a comma-separated list names, in the
// catalog's order. Unknown names are skipped.
export function enabledConnectors(list: string): ConnectorSpec[] {
  const names = new Set(list.split(",").map((s) => s.trim()));
  return ALL_CONNECTORS.filter((c) => names.has(c.id));
}

// connectorScope is the credential scope a connector asks for. It names no
// connection: the admin picks one at consent.
export function connectorScope(spec: ConnectorSpec): string {
  return `credential:${spec.provider}?${spec.actions.map((a) => `action=${a}`).join("&")}`;
}

const RELATION_METHODS = [
  "listRelations",
  "setUserRelation",
  "setSpaceRelation",
  "deleteRelation",
];

// connectorClientScope is everything a connector's own OAuth client asks for:
// its permission set, reading the members and their emails, the relationship
// methods if it sets relations, and its credential.
export function connectorClientScope(spec: ConnectorSpec): string {
  return [
    "atproto",
    `include:network.habitat.connector.${spec.id}.auth`,
    "space:org.atgrp.members?authority=*&action=read",
    "space:network.habitat.metadata?authority=*&action=read",
    ...(spec.relations ? RELATION_METHODS : []).map(
      (m) => `rpc:network.habitat.relationship.${m}?aud=*`,
    ),
    connectorScope(spec),
  ].join(" ");
}

const CREDENTIAL_PREFIX = "credential:";

// grantedCredentials reads a session's scope: the actions granted for each
// provider, whichever connections they're limited to. A credential scope
// with no action grants proxy, as pear reads it.
export function grantedCredentials(
  scope: string | undefined,
): Map<string, Set<string>> {
  const out = new Map<string, Set<string>>();
  for (const entry of (scope ?? "").split(" ")) {
    if (!entry.startsWith(CREDENTIAL_PREFIX)) continue;
    const rest = entry.slice(CREDENTIAL_PREFIX.length);
    const q = rest.indexOf("?");
    const provider = q < 0 ? rest : rest.slice(0, q);
    const actions = new URLSearchParams(q < 0 ? "" : rest.slice(q + 1)).getAll(
      "action",
    );
    const set = out.get(provider) ?? new Set<string>();
    for (const a of actions.length ? actions : ["proxy"]) set.add(a);
    out.set(provider, set);
  }
  return out;
}

// covers reports whether a session with scope can run spec: it holds every
// action the connector uses on its provider.
export function covers(
  scope: string | undefined,
  spec: ConnectorSpec,
): boolean {
  const held = grantedCredentials(scope).get(spec.provider);
  return !!held && spec.actions.every((a) => held.has(a));
}

// coversAll reports whether a session with scope granted holds everything
// spec's client asks for. Pear leaves a scope it grants in full as written,
// except a credential scope, which picking connections rewrites.
export function coversAll(
  granted: string | undefined,
  spec: ConnectorSpec,
): boolean {
  return covers(granted, spec) && holdsTheRest(granted, spec);
}

// holdsTheRest reports whether granted has all that spec's client asks for
// besides its credential.
function holdsTheRest(
  granted: string | undefined,
  spec: ConnectorSpec,
): boolean {
  const held = new Set((granted ?? "").split(" "));
  return connectorClientScope(spec)
    .split(" ")
    .every((s) => s.startsWith(CREDENTIAL_PREFIX) || held.has(s));
}

// lacksConnection reports whether all that granted misses is a connection of
// the group's to spec's source. Pear leaves the credential scope out when the
// admin authorizes without connecting the source (unless members may share
// their own accounts of it), and also when their roles allow none of it: the
// scope doesn't tell which.
export function lacksConnection(
  granted: string | undefined,
  spec: ConnectorSpec,
): boolean {
  return (
    !spec.memberConnections &&
    holdsTheRest(granted, spec) &&
    !grantedCredentials(granted).has(spec.provider)
  );
}
