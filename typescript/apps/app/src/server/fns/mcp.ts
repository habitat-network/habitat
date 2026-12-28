import { createServerFn } from "@tanstack/react-start";
import { network } from "api";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import { AppEnv } from "@/server/effect/services";
import { orgMcpUrl } from "@/server/mcp";
import { clientMetadata } from "@/server/oauth";
import { AtgrpHosts, atHost } from "@/server/xrpc/atgrpHosts";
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
      const mcp = yield* atHost((yield* Xrpc).asUser(did), org);
      const { servers } = yield* mcp.call(
        network.habitat.mcp.listServers.main,
        { params: { org } },
      );
      return servers;
    }),
  );

// getOrgMcpUrl is the org's MCP endpoint on the group's host, which MCP
// clients are pointed at (see orgMcpUrl).
export const getOrgMcpUrl = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(({ data }) => runEffect("mcp.url", orgMcpUrl(data.org)));

// getPearLink is what a link to one of pear's pages says of this app: the
// origin of the pear that hosts the group, and the app's OAuth client ID.
// Neither is secret.
export const getPearLink = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("mcp.pearLink", function* ({ org }) {
      const env = yield* AppEnv;
      const { origin } = yield* (yield* AtgrpHosts).hostOf(org);
      return {
        serverUrl: origin,
        clientId: clientMetadata(env.APP_BASE_URL).client_id!,
      };
    }),
  );

const AUTH_TYPES = ["oauth", "token", "manual"] as const;
const PRESETS = [
  "drive.google.com",
  "cloud.google.com",
  "calendar.google.com",
  "mail.google.com",
  "slack.com",
  "github.com",
] as const;
// McpPreset is the ID of a credential provider whose MCP server Habitat can
// set up.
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
      const mcp = yield* atHost((yield* Xrpc).asUser(did), org);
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
      const mcp = yield* atHost((yield* Xrpc).asUser(did), org);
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
      const mcp = yield* atHost((yield* Xrpc).asUser(did), org);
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
      const mcp = yield* atHost((yield* Xrpc).asUser(did), org);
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
      const mcp = yield* atHost((yield* Xrpc).asUser(did), org);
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
      const mcp = yield* atHost((yield* Xrpc).asUser(did), org);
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
      const mcp = yield* atHost((yield* Xrpc).asUser(did), org);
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
