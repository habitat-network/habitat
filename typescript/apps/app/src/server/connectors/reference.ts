import type { DidString } from "@atproto/syntax";
import {
  ConnectorGroup,
  ConnectorRegistry,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import {
  crawlStart,
  eventToWork,
  referenceConnector,
  SourceClient,
  type ReferenceBody,
  type SourceUser,
} from "@habitat-network/connector-reference";
import { hostConnector, withConnectorSession } from "./host";

export {
  crawlStart,
  identitiesSet,
} from "@habitat-network/connector-reference";

// The reference connector (typescript/connectors/reference), hosted in this
// Worker (./host.ts): it mirrors the fake chat source's channels into the
// group's spaces. Hosted here, it needs no deployment of its own: it is an
// OAuth client of its own, whose session for each group its group object
// holds, and its client_id is its consumer in pear's credential store. The
// source's API token and webhook secret stay in pear: the connector sends
// every source request through network.habitat.credential.proxy and checks
// webhooks with network.habitat.credential.verifyWebhook.
//
// Its webhooks come only to each group's own route,
// /connectors/reference/webhook/<group DID>; the cron trigger enqueues each
// group's periodic crawl, which reconciles what webhooks missed.

export class ReferenceConnectorGroup extends withConnectorSession(
  ConnectorGroup<Env>,
  "reference",
) {}

export class ReferenceConnectorRegistry extends ConnectorRegistry<Env> {}

export const reference = hostConnector<ReferenceBody>({
  id: "reference",
  connector: () => referenceConnector,
  group: (env) => env.REFERENCE_CONNECTOR,
  registry: (env) => env.REFERENCE_CONNECTOR_REGISTRY,
  queues: (env) =>
    ({
      access: env.REFERENCE_CONNECTOR_ACCESS,
      content: env.REFERENCE_CONNECTOR_CONTENT,
    }) as LaneQueues<ReferenceBody>,
  queueNames: ["connector-reference-access", "connector-reference-content"],
  crawlStart,
  webhook: {
    // Unknown groups and bad signatures are refused before the body is read.
    parseAfterVerify: true,
    acceptedStatus: 204,
    toWork: (_request, payload) => {
      const event = payload as {
        type?: unknown;
        channelId?: unknown;
        messageId?: unknown;
      };
      return eventToWork({
        type: String(event.type ?? ""),
        channelId:
          typeof event.channelId === "string" ? event.channelId : undefined,
        messageId:
          typeof event.messageId === "string" ? event.messageId : undefined,
      });
    },
  },
});

export const referenceGroup = reference.groupOf;
export const referenceRegistry = reference.registryOf;
export const enqueueReference = reference.enqueue;

// listSourceUsers lists the source's users, through pear's proxy with the
// group's connection, for linking them to members.
export function listSourceUsers(
  env: Env,
  org: DidString,
): Promise<SourceUser[]> {
  return new SourceClient(reference.sourceFetch(env, org)).allUsers();
}
