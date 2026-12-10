import { createServerFn } from "@tanstack/react-start";
import { network } from "api";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { currentMember } from "@/server/effect/services";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import { AppEnv } from "@/server/effect/services";
import { orgMcpUrl } from "@/server/mcp";
import { Xrpc } from "@/server/xrpc/client";

// MCP servers: the tools members' agents can call inside the group, served
// through pear's MCP gateway. Adding, editing and removing a server needs a
// role granting rpc: permission for those methods; connecting one's own account (OAuth or a token) is each
// member's own.

export type McpServerView = network.habitat.mcp.listServers.ServerWithStatus;
type Uri = `${string}:${string}`;

export type SearchBackend = network.habitat.mcp.search.Backend;

// SearchResultView is one search hit, flattened to what the page shows (a
// record's value stays on the server).
export interface SearchResultView {
  backend: string;
  kind: string;
  id: string;
  title: string | null;
  url: string | null;
  snippet: string | null;
  space: string | null;
  collection: string | null;
}

export interface SearchPage {
  results: SearchResultView[];
  cursor: string | null;
  backends: SearchBackend[];
}

const ServerFields = { id: Schema.String };

export const listMcpServers = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("mcp.list", function* ({ did, org }) {
      const mcp = (yield* Xrpc).asUser(did).atHost;
      const { servers } = yield* mcp.call(
        network.habitat.mcp.listServers.main,
        { params: { org } },
      );
      return servers;
    }),
  );

// getOrgMcpUrl is the org's MCP endpoint on the Habitat instance, which MCP
// clients are pointed at (see orgMcpUrl).
export const getOrgMcpUrl = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(({ data }) => runEffect("mcp.url", orgMcpUrl(data.org)));

const AUTH_TYPES = ["oauth", "token", "manual"] as const;
const PRESETS = [
  "google-drive",
  "google-cloud",
  "google-calendar",
  "gmail",
  "slack",
  "github",
] as const;
// McpPreset is a connector Habitat knows how to set up.
export type McpPreset = (typeof PRESETS)[number];

export const addMcpServer = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      name: Schema.String,
      description: Schema.optional(Schema.String),
      preset: Schema.optional(Schema.Literals(PRESETS)),
      url: Schema.optional(Schema.String),
      authType: Schema.optional(Schema.Literals(AUTH_TYPES)),
      clientId: Schema.optional(Schema.String),
      clientSecret: Schema.optional(Schema.String),
    }),
  )
  .handler(
    orgFn("mcp.add", function* ({ did, org }, data) {
      const mcp = (yield* Xrpc).asUser(did).atHost;
      const { org: _org, url, ...input } = data;
      const { server } = yield* mcp.call(network.habitat.mcp.addServer.main, {
        body: { org, ...input, url: url as Uri | undefined },
      });
      yield* Effect.logInfo("added MCP server", { org, id: server.id });
      return server;
    }),
  );

export const updateMcpServer = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      id: Schema.String,
      description: Schema.optional(Schema.String),
      url: Schema.optional(Schema.String),
    }),
  )
  .handler(
    orgFn("mcp.update", function* ({ did, org }, data) {
      const mcp = (yield* Xrpc).asUser(did).atHost;
      const { server } = yield* mcp.call(
        network.habitat.mcp.updateServer.main,
        {
          body: {
            org,
            id: data.id,
            description: data.description,
            url: data.url as Uri | undefined,
          },
        },
      );
      return server;
    }),
  );

export const removeMcpServer = createServerFn({ method: "POST" })
  .validator(orgInput(ServerFields))
  .handler(
    orgFn("mcp.remove", function* ({ did, org }, data) {
      const mcp = (yield* Xrpc).asUser(did).atHost;
      yield* mcp.call(network.habitat.mcp.removeServer.main, {
        body: { org, id: data.id },
      });
      yield* Effect.logInfo("removed MCP server", { org, id: data.id });
    }),
  );

// connectMcpServer starts connecting the member's own account to a server:
// for an OAuth server it returns the provider's authorization URL to send
// the browser to; for a token server it stores the token given.
export const connectMcpServer = createServerFn({ method: "POST" })
  .validator(
    orgInput({ id: Schema.String, token: Schema.optional(Schema.String) }),
  )
  .handler(
    orgFn("mcp.connect", function* ({ did, org }, data) {
      const mcp = (yield* Xrpc).asUser(did).atHost;
      const out = yield* mcp.call(network.habitat.mcp.startAuthorization.main, {
        body: { org, id: data.id, token: data.token },
      });
      if (data.token) {
        // pear stores a token without trying it, so try it here: a token
        // the server doesn't accept, or a server that can't be reached,
        // shouldn't leave the member shown as connected.
        const probe = yield* mcp.call(network.habitat.mcp.debug.main, {
          body: { org, id: data.id, method: "tools/list" },
        });
        if (!probe.ok) {
          yield* mcp
            .call(network.habitat.mcp.disconnectServer.main, {
              body: { org, id: data.id },
            })
            .pipe(Effect.ignore);
          return yield* new BadRequest({
            message: connectFailureMessage(probe.error),
          });
        }
      }
      return out;
    }),
  );

// connectFailureMessage is what a member is told when a server turned down
// the token they gave.
export function connectFailureMessage(error: string | undefined): string {
  return `Couldn't reach this server with that token${error ? `: ${error}` : ""}. Check the token and the server's URL.`;
}

export const disconnectMcpServer = createServerFn({ method: "POST" })
  .validator(orgInput(ServerFields))
  .handler(
    orgFn("mcp.disconnect", function* ({ did, org }, data) {
      const mcp = (yield* Xrpc).asUser(did).atHost;
      yield* mcp.call(network.habitat.mcp.disconnectServer.main, {
        body: { org, id: data.id },
      });
    }),
  );

export interface McpToolView {
  name: string;
  title: string | null;
  description: string | null;
}

export interface McpToolsView {
  tools: McpToolView[];
  // Why the tools couldn't be listed, e.g. the caller isn't connected yet.
  error: string | null;
}

// listMcpTools lists the tools a server offers, by making a tools/list
// request to it as the member (so it needs the member to be connected).
export const listMcpTools = createServerFn({ method: "GET" })
  .validator(orgInput(ServerFields))
  .handler(
    orgFn("mcp.tools", function* ({ did, org }, data) {
      const mcp = (yield* Xrpc).asUser(did).atHost;
      const out = yield* mcp.call(network.habitat.mcp.debug.main, {
        body: { org, id: data.id, method: "tools/list" },
      });
      if (!out.ok || !out.result) {
        return {
          tools: [],
          error: out.error ?? "The server returned no result",
        } satisfies McpToolsView;
      }
      const parsed = JSON.parse(out.result) as {
        tools?: {
          name: string;
          title?: string;
          description?: string;
        }[];
      };
      return {
        tools: (parsed.tools ?? []).map((t) => ({
          name: t.name,
          title: t.title ?? null,
          description: t.description ?? null,
        })),
        error: null,
      } satisfies McpToolsView;
    }),
  );

// searchGroup runs one page of a federated search over the group's Habitat
// records and the member's connected MCP servers: a new search with query,
// or the next page of one with cursor. pear waits up to 10s for results.
export const searchGroup = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      query: Schema.optional(Schema.String),
      cursor: Schema.optional(Schema.String),
    }),
  )
  .handler(
    orgFn("search.query", function* ({ did, org }, data) {
      const mcp = (yield* Xrpc).asUser(did).atHost;
      const page = yield* mcp.call(network.habitat.mcp.search.main, {
        validateResponse: false,
        body: data.cursor
          ? { org, cursor: data.cursor }
          : { org, query: data.query ?? "" },
      });
      yield* Effect.logDebug("search", {
        results: page.results.length,
        backends: page.backends.map((b) => `${b.id}:${b.status}`),
      });
      return {
        results: page.results.map((r): SearchResultView => ({
          backend: r.backend,
          kind: r.kind,
          id: r.id,
          title: r.title ?? null,
          url: r.url ?? null,
          snippet: r.snippet ?? null,
          space: r.record?.space ?? null,
          collection: r.record?.collection ?? null,
        })),
        cursor: page.cursor ?? null,
        backends: page.backends,
      } satisfies SearchPage;
    }),
  );

// listConnectedApps lists the apps the member has authorized to act for
// them.
export const listConnectedApps = createServerFn({ method: "GET" }).handler(() =>
  runEffect(
    "connections.apps",
    Effect.gen(function* () {
      const did = yield* currentMember;
      const xrpc = yield* Xrpc;
      // Apps are authorized where the member signs in. A member on another
      // PDS authorizes them there, so the instance has none to list (and
      // would answer a call proxied through their PDS with a 401, which
      // would sign them out).
      const env = yield* AppEnv;
      const { issuer } = yield* xrpc.asUser(did).status;
      if (
        issuer &&
        new URL(issuer).origin !== new URL(env.APP_HABITAT_URL).origin
      )
        return [];
      const { apps } = yield* xrpc
        .asUser(did)
        .atHost.call(network.habitat.listConnectedApps.main);
      return apps;
    }),
  ),
);

// McpToolCallView is one entry of the MCP audit log: a tool call made
// through the group's MCP endpoint.
export interface McpToolCallView {
  id: string;
  calledAt: string;
  // The account the call was made as, and the member who authorized it when
  // that account is the group.
  actor: string;
  authorizer: string | null;
  client: {
    id: string | null;
    // The OAuth client's registered name, else the MCP clientInfo name.
    name: string | null;
    uri: string | null;
    logoUri: string | null;
    implementation: string | null;
  };
  sessionId: string | null;
  tool: string;
  server: string | null;
  serverTool: string | null;
  arguments: string | null;
  argumentsTruncated: boolean;
  outcome: string;
  error: string | null;
  durationMs: number;
  resultBytes: number;
}

export interface McpToolCallPage {
  calls: McpToolCallView[];
  cursor: string | null;
}

// listMcpToolCalls reads a page of the group's MCP audit log, newest first.
// pear shows admins every member's calls and anyone else only their own;
// mine asks for only the member's own either way.
export const listMcpToolCalls = createServerFn({ method: "GET" })
  .validator(
    orgInput({
      mine: Schema.optional(Schema.Boolean),
      cursor: Schema.optional(Schema.String),
    }),
  )
  .handler(
    orgFn("mcp.toolCalls", function* ({ did, org }, data) {
      const mcp = (yield* Xrpc).asUser(did).atHost;
      const page = yield* mcp.call(network.habitat.mcp.listToolCalls.main, {
        params: {
          org,
          ...(data.mine ? { actor: did } : {}),
          ...(data.cursor ? { cursor: data.cursor } : {}),
        },
      });
      return {
        calls: page.calls.map((c): McpToolCallView => ({
          id: c.id,
          calledAt: c.calledAt,
          actor: c.actor,
          authorizer: c.authorizer ?? null,
          client: {
            id: c.client.clientId ?? null,
            name: c.client.name || c.client.implementationName || null,
            uri: c.client.uri ?? null,
            logoUri: c.client.logoUri ?? null,
            implementation: c.client.implementationName
              ? [c.client.implementationName, c.client.implementationVersion]
                  .filter(Boolean)
                  .join(" ")
              : null,
          },
          sessionId: c.sessionId ?? null,
          tool: c.tool,
          server: c.server ?? null,
          serverTool: c.serverTool ?? null,
          arguments: c.arguments ?? null,
          argumentsTruncated: c.argumentsTruncated ?? false,
          outcome: c.outcome,
          error: c.error ?? null,
          durationMs: c.durationMs,
          resultBytes: c.resultBytes ?? 0,
        })),
        cursor: page.cursor ?? null,
      } satisfies McpToolCallPage;
    }),
  );
