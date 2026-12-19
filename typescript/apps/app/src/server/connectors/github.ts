import type { DidString } from "@atproto/syntax";
import {
  ConnectorRegistry,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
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
import { AppConnectorGroup, hostConnector } from "./host";

export {
  crawlStart as githubCrawlStart,
  identitiesSet as githubIdentitiesSet,
} from "@habitat-network/connector-github";

// The GitHub connector (typescript/connectors/github), hosted in this Worker
// (./host.ts): the installation token, the App's private key and its
// webhook secret stay in pear. A group connects through Habitat's GitHub App
// or the org's own. Habitat's App sends every installation's deliveries to
// this Worker's /connectors/github/webhook, which routes each by its
// installation to the groups that installed it; an org's own App sends
// them to /connectors/github/webhook/<group DID>.
//
// GitHub sends `ping` when the App is created or its webhook changed,
// before the group is connected, so there is no connection yet for pear to
// verify with: it is answered unverified and changes nothing. GitHub
// doesn't retry a failed delivery on its own; the periodic crawl picks up
// what one missed.

export class GitHubConnectorGroup extends AppConnectorGroup {}

export class GitHubConnectorRegistry extends ConnectorRegistry<Env> {}

// GITHUB_SHARED_WEBHOOK_PATH is where Habitat's GitHub App sends every
// installation's deliveries: its webhook URL, set once where the App is
// configured.
export const GITHUB_SHARED_WEBHOOK_PATH = "/connectors/github/webhook";

const eventOf = (request: Request) =>
  request.headers.get("x-github-event") ?? "";

export const github = hostConnector<GitHubBody>({
  id: "github",
  connector: () => githubConnector,
  group: (env) => env.GITHUB_CONNECTOR,
  registry: (env) => env.GITHUB_CONNECTOR_REGISTRY,
  queues: (env) =>
    ({
      access: env.GITHUB_CONNECTOR_ACCESS,
      content: env.GITHUB_CONNECTOR_CONTENT,
    }) as LaneQueues<GitHubBody>,
  queueNames: ["connector-github-access", "connector-github-content"],
  crawlStart,
  webhook: {
    sharedPath: GITHUB_SHARED_WEBHOOK_PATH,
    unverified: (request) =>
      eventOf(request) === "ping"
        ? new Response(null, { status: 204 })
        : undefined,
    accountOf: webhookAccountOf,
    toWork: (request, payload) => eventToWork(eventOf(request), payload),
  },
});

export const githubGroup = github.groupOf;
export const githubRegistry = github.registryOf;
export const enqueueGitHub = github.enqueue;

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
  const account = (await githubGroup(env, org).getSetting("account")) as
    Account | undefined;
  if (!account) return [];
  const source = new GitHubClient(github.sourceFetch(env, org));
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
