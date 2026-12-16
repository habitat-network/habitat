// The reference connector's Worker: OAuth connect, the fake source's webhooks,
// an admin API (shared bearer token, findings 8), the two queue consumers and
// the periodic sync. Handlers are in handlers.ts; everything for a group goes
// through its ConnectorGroup Durable Object.

import { runBatch, type Did, type Envelope } from "@habitat-network/connector-sdk";
import {
  ConnectorGroup as BaseConnectorGroup,
  ConnectorRegistry,
  errorText,
  fromRpcError,
  groupStub,
  handleCallback,
  handleClientMetadata,
  handleConnect,
  registryStub,
  sendEnvelopes,
  workerContext,
  CALLBACK_PATH,
  CLIENT_METADATA_PATH,
  type ConnectorApp,
  type ConnectorEnv,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import {
  crawlStart,
  eventToWork,
  identitiesChanged,
  MESSAGE_COLLECTION,
  referenceConnector,
  SPACE_TYPE,
  type ReferenceBody,
} from "./handlers.ts";

export interface Env extends ConnectorEnv {
  ACCESS_QUEUE: Queue<Envelope<ReferenceBody>>;
  CONTENT_QUEUE: Queue<Envelope<ReferenceBody>>;
  /** Bearer token for /admin routes; empty refuses every admin call. */
  CONNECTOR_ADMIN_TOKEN: string;
}

/**
 * One space: scope naming the channel type, the message collection (no
 * lexicon declares it, findings 2), every record action, and space
 * create/update/delete. (A Worker entry may export only handlers and classes,
 * so these stay module-private.)
 */
const SCOPE =
  "atproto " +
  `space:${SPACE_TYPE}?collection=${MESSAGE_COLLECTION}` +
  "&action=read&action=create&action=update&action=delete" +
  "&manage=create&manage=update&manage=delete";

const APP: ConnectorApp = { name: "Habitat reference connector", scope: SCOPE };

export class ConnectorGroup extends BaseConnectorGroup<Env> {
  protected readonly app = APP;
}
export { ConnectorRegistry };

const queues = (env: Env): LaneQueues<ReferenceBody> => ({
  access: env.ACCESS_QUEUE,
  content: env.CONTENT_QUEUE,
});

const json = (status: number, body: unknown) => Response.json(body, { status });
const error = (status: number, message: string) => json(status, { error: message });

/** Constant-time string equality (lengths are not secret). */
function sameToken(a: string, b: string): boolean {
  const x = new TextEncoder().encode(a);
  const y = new TextEncoder().encode(b);
  if (x.length !== y.length) return false;
  let diff = 0;
  for (let i = 0; i < x.length; i++) diff |= x[i]! ^ y[i]!;
  return diff === 0;
}

function isAdmin(request: Request, env: Env): boolean {
  const header = request.headers.get("authorization") ?? "";
  const token = header.startsWith("Bearer ") ? header.slice("Bearer ".length) : "";
  return !!env.CONNECTOR_ADMIN_TOKEN && sameToken(token, env.CONNECTOR_ADMIN_TOKEN);
}

function groupParam(raw: string): Did | undefined {
  const did = decodeURIComponent(raw);
  return /^did:[a-z]+:[A-Za-z0-9._:%-]+$/.test(did) ? (did as Did) : undefined;
}

async function webhook(request: Request, env: Env, group: Did): Promise<Response> {
  const raw = await request.text();
  const ok = await groupStub(env, group).verifyWebhook(raw, request.headers.get("x-fake-signature"));
  if (!ok) return error(401, "bad signature");
  let event: { type?: unknown };
  try {
    event = JSON.parse(raw) as { type?: unknown };
  } catch {
    return error(400, "body is not JSON");
  }
  if (typeof event?.type !== "string") return error(400, "event has no type");
  const work = eventToWork(event as Parameters<typeof eventToWork>[0]);
  await sendEnvelopes(queues(env), group, work);
  return json(202, { enqueued: work.length });
}

async function putSettings(request: Request, env: Env, group: Did): Promise<Response> {
  let body: { source?: unknown; identities?: unknown };
  try {
    body = (await request.json()) as typeof body;
  } catch {
    return error(400, "body is not JSON");
  }
  const stub = groupStub(env, group);
  if (body.source !== undefined) await stub.setSetting("source", body.source);
  if (body.identities !== undefined) {
    await stub.setSetting("identities", body.identities);
    await sendEnvelopes(queues(env), group, identitiesChanged());
  }
  return new Response(null, { status: 204 });
}

async function sync(env: Env, group: Did): Promise<Response> {
  const work = crawlStart();
  await sendEnvelopes(queues(env), group, work);
  return json(202, { enqueued: work.length });
}

/**
 * What pear holds for the group: each channel space (as pear lists the
 * group's spaces of the channel type), its members and its message records,
 * read through the group's session.
 */
async function records(env: Env, group: Did): Promise<Response> {
  const stub = groupStub(env, group);
  try {
    const uris = await stub.listSpaces(SPACE_TYPE);
    const spaces = await Promise.all(
      uris.map(async (uri) => ({
        uri,
        members: await stub.listMembers(uri),
        records: await stub.listRecords(uri, MESSAGE_COLLECTION),
      })),
    );
    return json(200, { spaces });
  } catch (err) {
    return error(502, errorText(fromRpcError(err)));
  }
}

/**
 * Whether the group connected through OAuth. Checked before anything touches
 * the group's Durable Object, which would otherwise create storage for any
 * DID in a URL (findings 24).
 */
const connected = (env: Env, group: Did) => registryStub(env).hasGroup(group);

async function route(request: Request, env: Env): Promise<Response> {
  const url = new URL(request.url);
  const path = url.pathname;
  const method = request.method;

  if (method === "GET" && path === CLIENT_METADATA_PATH) return handleClientMetadata(env, APP);
  if (method === "GET" && path === "/connect") return handleConnect(request, env, APP);
  if (method === "GET" && path === CALLBACK_PATH) return handleCallback(request, env, APP);

  const hook = path.match(/^\/webhook\/([^/]+)$/);
  if (hook) {
    if (method !== "POST") return error(405, "POST only");
    const group = groupParam(hook[1]!);
    if (!group) return error(400, "bad group DID");
    if (!(await connected(env, group))) return error(404, "group not connected");
    return webhook(request, env, group);
  }

  const admin = path.match(/^\/admin\/groups\/([^/]+)\/(settings|sync|records)$/);
  if (admin) {
    if (!isAdmin(request, env)) return error(401, "admin token required");
    const group = groupParam(admin[1]!);
    if (!group) return error(400, "bad group DID");
    if (!(await connected(env, group))) return error(404, "group not connected");
    const action = `${method} ${admin[2]}`;
    if (action === "PUT settings") return putSettings(request, env, group);
    if (action === "POST sync") return sync(env, group);
    if (action === "GET records") return records(env, group);
    return error(405, `${method} not allowed here`);
  }
  if (method === "GET" && path === "/admin/groups") {
    if (!isAdmin(request, env)) return error(401, "admin token required");
    return json(200, { groups: await registryStub(env).listGroups() });
  }

  return error(404, "not found");
}

export default {
  fetch: (request, env) => route(request, env),

  async queue(batch, env) {
    await runBatch(batch, workerContext(env, queues(env)), referenceConnector);
  },

  async scheduled(_controller, env) {
    const groups = await registryStub(env).listGroups();
    for (const group of groups) {
      try {
        await sendEnvelopes(queues(env), group, crawlStart());
      } catch (err) {
        console.error("periodic sync not enqueued", { group, error: errorText(err) });
      }
    }
  },
} satisfies ExportedHandler<Env, Envelope<ReferenceBody>>;
