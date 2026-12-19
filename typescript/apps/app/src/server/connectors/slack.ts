import type { DidString } from "@atproto/syntax";
import {
  ConnectorRegistry,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import {
  crawlStart,
  eventToWork,
  slackConnector,
  SlackClient,
  urlVerificationChallenge,
  webhookAccountOf,
  type SlackBody,
  type SlackUser,
} from "@habitat-network/connector-slack";
import { AppConnectorGroup, hostConnector } from "./host";

export {
  crawlStart as slackCrawlStart,
  identitiesSet as slackIdentitiesSet,
  suggestIdentities as suggestSlackIdentities,
} from "@habitat-network/connector-slack";

// The Slack connector (typescript/connectors/slack), hosted in this Worker
// (./host.ts): the workspace's bot token and the Slack app's signing secret
// stay in pear. A group connects through Habitat's Slack app or the org's
// own. Habitat's app sends every workspace's events to this Worker's
// /connectors/slack/webhook, which routes each by its workspace to the
// groups connected to it; an org's own app sends them to
// /connectors/slack/webhook/<group DID>.
//
// Slack checks a Request URL with url_verification when an admin enters it
// in the Slack app's settings, usually before the workspace is connected,
// so there is no connection yet for pear to verify with. The challenge is
// answered unverified: echoing it discloses nothing. Slack retries a
// request not answered in 3 s, and work is idempotent, so a retry costs
// only a repeat read.

export class SlackConnectorGroup extends AppConnectorGroup {}

export class SlackConnectorRegistry extends ConnectorRegistry<Env> {}

// SLACK_SHARED_WEBHOOK_PATH is where Habitat's Slack app sends every workspace's
// events: its Request URL, set once where the app is configured.
export const SLACK_SHARED_WEBHOOK_PATH = "/connectors/slack/webhook";

export const slack = hostConnector<SlackBody>({
  id: "slack",
  connector: () => slackConnector,
  group: (env) => env.SLACK_CONNECTOR,
  registry: (env) => env.SLACK_CONNECTOR_REGISTRY,
  queues: (env) =>
    ({
      access: env.SLACK_CONNECTOR_ACCESS,
      content: env.SLACK_CONNECTOR_CONTENT,
    }) as LaneQueues<SlackBody>,
  queueNames: ["connector-slack-access", "connector-slack-content"],
  crawlStart,
  webhook: {
    sharedPath: SLACK_SHARED_WEBHOOK_PATH,
    unverified: (_request, payload) => {
      const challenge = urlVerificationChallenge(payload);
      return challenge === undefined ? undefined : Response.json({ challenge });
    },
    accountOf: webhookAccountOf,
    toWork: (_request, payload) => eventToWork(payload),
  },
});

export const slackGroup = slack.groupOf;
export const slackRegistry = slack.registryOf;
export const enqueueSlack = slack.enqueue;

// listSlackUsers lists the workspace's users through pear's proxy, for
// linking them to members.
export function listSlackUsers(env: Env, org: DidString): Promise<SlackUser[]> {
  return new SlackClient(slack.sourceFetch(env, org)).allUsers();
}
