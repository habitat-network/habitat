import type { DidString } from "@atproto/syntax";
import {
  ConnectorGroup,
  ConnectorRegistry,
  fromRpcError,
  groupStubIn,
  registryStubIn,
  routeSharedWebhook,
  sendEnvelopes,
  workerContext,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import {
  runBatch,
  sourceFetch,
  type Envelope,
  type FetchHandler,
} from "@habitat-network/connector-sdk";
import {
  crawlStart,
  eventToWork,
  GONE,
  githubConnector,
  GitHubClient,
  webhookAccountOf,
  type GitHubBody,
  type GitHubUser,
} from "@habitat-network/connector-github";

export {
  crawlStart as githubCrawlStart,
  identitiesSet as githubIdentitiesSet,
} from "@habitat-network/connector-github";
import { sessionHosts } from "@/server/xrpc/transport";

// The GitHub connector (typescript/connectors/github), hosted in this Worker
// like the Slack connector (./slack.ts): it reaches pear with the group's
// session, and the installation token, the App's private key and its
// webhook secret stay in pear. A group connects through Habitat's GitHub App
// or the org's own. Habitat's App sends every installation's deliveries to
// this Worker's /connectors/github/webhook, which routes each by its
// installation to the groups that installed it; an org's own App sends
// them to /connectors/github/webhook/<group DID>.

export class GitHubConnectorGroup extends ConnectorGroup<Env> {
  protected pearFetch(): FetchHandler {
    const host = sessionHosts(this.env).group(this.did as DidString);
    return (path, init) => host.fetch(path as `/${string}`, init);
  }
}

export class GitHubConnectorRegistry extends ConnectorRegistry<Env> {}

export function githubGroup(env: Env, org: DidString) {
  return groupStubIn(env.GITHUB_CONNECTOR, org);
}

export function githubRegistry(env: Env) {
  return registryStubIn(env.GITHUB_CONNECTOR_REGISTRY);
}

/** The installation's account, as the connector recorded it on its first crawl. */
interface Account {
  id: number;
  login: string;
  type?: string;
}

// listGitHubUsers lists the installation account's people (an
// organization's members, or the user) through pear's proxy, with their
// public emails, for linking them to members. Empty until the first crawl
// has seen the account.
export async function listGitHubUsers(
  env: Env,
  org: DidString,
): Promise<GitHubUser[]> {
  const group = githubGroup(env, org);
  const account = (await group.getSetting("account")) as Account | undefined;
  if (!account) return [];
  const source = new GitHubClient(
    sourceFetch(async (req) => {
      try {
        const res = await group.sourceRequest(req);
        return {
          ...res,
          headers: res.headers.map(([n, v]): [string, string] => [
            n ?? "",
            v ?? "",
          ]),
        };
      } catch (err) {
        throw fromRpcError(err);
      }
    }),
  );
  const people =
    account.type === "Organization"
      ? await source.allOrgMembers(account.login)
      : [account];
  if (people === GONE) return [];
  const users: GitHubUser[] = [];
  for (const p of people) {
    const user = await source.getUser(p.id);
    if (user !== GONE && user.type !== "Bot") users.push(user);
  }
  return users;
}

function queues(env: Env): LaneQueues<GitHubBody> {
  return {
    access: env.GITHUB_CONNECTOR_ACCESS,
    content: env.GITHUB_CONNECTOR_CONTENT,
  } as LaneQueues<GitHubBody>;
}

export function enqueueGitHub(
  env: Env,
  org: DidString,
  work: { lane: "access" | "content"; body: GitHubBody }[],
): Promise<void> {
  return sendEnvelopes(queues(env), org, work);
}

const QUEUES = new Set(["connector-github-access", "connector-github-content"]);

// handleGitHubQueue runs a batch from either of the connector's queues;
// false when the batch is from some other queue.
export async function handleGitHubQueue(
  batch: MessageBatch<unknown>,
  env: Env,
): Promise<boolean> {
  if (!QUEUES.has(batch.queue)) return false;
  await runBatch(
    batch as MessageBatch<Envelope>,
    workerContext(env.GITHUB_CONNECTOR, queues(env)),
    githubConnector,
  );
  return true;
}

// refreshGitHubWebhookAccount records the installation by which deliveries
// of Habitat's shared GitHub App reach the group, or forgets it when the
// group connected through the org's own App.
export async function refreshGitHubWebhookAccount(
  env: Env,
  org: DidString,
): Promise<void> {
  const account = await githubGroup(env, org).sharedWebhookAccount();
  await githubRegistry(env).setWebhookAccount(org, account);
}

// crawlGitHubGroups enqueues every connected group's periodic crawl, and
// refreshes how Habitat's shared App's deliveries reach it: an admin may
// have reinstalled the App, or connected another.
export async function crawlGitHubGroups(env: Env): Promise<void> {
  for (const org of await githubRegistry(env).listGroups()) {
    await refreshGitHubWebhookAccount(env, org as DidString).catch((err) =>
      console.error("github: refreshing the webhook account failed", {
        org,
        error: err instanceof Error ? err.message : String(err),
      }),
    );
    await enqueueGitHub(env, org as DidString, crawlStart());
  }
}

const WEBHOOK_PATH =
  /^\/connectors\/github\/webhook\/(did:[a-z]+:[a-zA-Z0-9._:%-]+)$/;

// GITHUB_SHARED_WEBHOOK_PATH is where Habitat's GitHub App sends every
// installation's deliveries: its webhook URL, set once where the App is
// configured.
export const GITHUB_SHARED_WEBHOOK_PATH = "/connectors/github/webhook";

export function isGitHubWebhook(url: URL): boolean {
  return (
    url.pathname === GITHUB_SHARED_WEBHOOK_PATH ||
    WEBHOOK_PATH.test(url.pathname)
  );
}

// handleGitHubWebhook takes one webhook delivery: for a group, at its own
// URL, or from Habitat's App, for the groups that installed it where the
// delivery is from. Pear checks a delivery is about the group's own
// installation as it verifies it.
//
// GitHub sends `ping` when the App is created or its webhook changed,
// before the group is connected, so there is no connection yet for pear to
// verify with: it is answered unverified and changes nothing. Every other
// delivery is verified by pear with the group's connection before it
// becomes work. GitHub doesn't retry a failed delivery on its own; the
// periodic crawl picks up what one missed.
export async function handleGitHubWebhook(
  request: Request,
  env: Env,
): Promise<Response> {
  if (request.method !== "POST") {
    return new Response("method not allowed", { status: 405 });
  }
  const path = new URL(request.url).pathname;
  const org = WEBHOOK_PATH.exec(path)?.[1];
  if (!org && path !== GITHUB_SHARED_WEBHOOK_PATH) {
    return new Response("not found", { status: 404 });
  }
  const event = request.headers.get("x-github-event") ?? "";
  if (event === "ping") return new Response(null, { status: 204 });
  const raw = await request.text();
  let payload: unknown;
  try {
    payload = JSON.parse(raw);
  } catch {
    return new Response("bad body", { status: 400 });
  }
  const headers: Record<string, string> = {};
  request.headers.forEach((value, name) => {
    headers[name] = value;
  });

  if (!org) {
    // Habitat's App: to the groups that installed it where the delivery is from.
    return routeSharedWebhook({
      account: webhookAccountOf(payload),
      groups: (account) => githubRegistry(env).groupsForWebhookAccount(account),
      backfill: async () => {
        for (const org of await githubRegistry(
          env,
        ).groupsWithoutWebhookAccount()) {
          await refreshGitHubWebhookAccount(env, org as DidString).catch(
            (err) =>
              console.error("github: refreshing the webhook account failed", {
                org,
                error: err instanceof Error ? err.message : String(err),
              }),
          );
        }
      },
      deliver: async (group) => {
        const g = group as DidString;
        const valid = await githubGroup(env, g).verifyWebhook(raw, headers);
        if (valid) await enqueueGitHub(env, g, eventToWork(event, payload));
        return valid;
      },
    });
  }

  if (!(await githubRegistry(env).hasGroup(org))) {
    return new Response("not found", { status: 404 });
  }
  let valid: boolean;
  try {
    valid = await githubGroup(env, org as DidString).verifyWebhook(
      raw,
      headers,
    );
  } catch (err) {
    console.error("github webhook: verification failed", {
      org,
      error: err instanceof Error ? err.message : String(err),
    });
    return new Response("verification unavailable", { status: 503 });
  }
  if (!valid) return new Response("bad signature", { status: 401 });
  await enqueueGitHub(env, org as DidString, eventToWork(event, payload));
  return new Response(null, { status: 200 });
}
