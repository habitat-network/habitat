import type { DidString } from "@atproto/syntax";
import {
  ConnectorGroup,
  ConnectorRegistry,
  fromRpcError,
  groupStubIn,
  registryStubIn,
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
  DriveClient,
  driveConnector,
  pollChanges,
  type DirectoryUser,
  type DriveBody,
} from "@habitat-network/connector-drive";

export {
  crawlStart as driveCrawlStart,
  identitiesSet as driveIdentitiesSet,
  pollChanges as drivePollChanges,
} from "@habitat-network/connector-drive";
import { sessionHosts } from "@/server/xrpc/transport";

// The Google Drive connector (typescript/connectors/drive), hosted in this
// Worker like the GitHub connector (./github.ts): it reaches pear with the
// group's session, and the admin's Google token and the org's OAuth client
// secret stay in pear. Drive has no webhook a Worker can take without
// renewing a watch channel each week, so the connector polls Drive's
// changes feed on a short cron, and crawls everything on the long one.

export class DriveConnectorGroup extends ConnectorGroup<Env> {
  protected pearFetch(): FetchHandler {
    const host = sessionHosts(this.env).group(this.did as DidString);
    return (path, init) => host.fetch(path as `/${string}`, init);
  }
}

export class DriveConnectorRegistry extends ConnectorRegistry<Env> {}

export function driveGroup(env: Env, org: DidString) {
  return groupStubIn(env.DRIVE_CONNECTOR, org);
}

export function driveRegistry(env: Env) {
  return registryStubIn(env.DRIVE_CONNECTOR_REGISTRY);
}

// listDriveUsers lists the Workspace account's users through pear's proxy,
// for linking them to members: Drive names a user by email.
export async function listDriveUsers(
  env: Env,
  org: DidString,
): Promise<DirectoryUser[]> {
  const group = driveGroup(env, org);
  const source = new DriveClient(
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
  return (await source.allUsers()).filter((u) => !u.suspended);
}

function queues(env: Env): LaneQueues<DriveBody> {
  return {
    access: env.DRIVE_CONNECTOR_ACCESS,
    content: env.DRIVE_CONNECTOR_CONTENT,
  } as LaneQueues<DriveBody>;
}

export function enqueueDrive(
  env: Env,
  org: DidString,
  work: { lane: "access" | "content"; body: DriveBody }[],
): Promise<void> {
  return sendEnvelopes(queues(env), org, work);
}

const QUEUES = new Set(["connector-drive-access", "connector-drive-content"]);

// handleDriveQueue runs a batch from either of the connector's queues;
// false when the batch is from some other queue.
export async function handleDriveQueue(
  batch: MessageBatch<unknown>,
  env: Env,
): Promise<boolean> {
  if (!QUEUES.has(batch.queue)) return false;
  await runBatch(
    batch as MessageBatch<Envelope>,
    workerContext(env.DRIVE_CONNECTOR, queues(env)),
    driveConnector,
  );
  return true;
}

// crawlDriveGroups enqueues every connected group's periodic crawl.
export async function crawlDriveGroups(env: Env): Promise<void> {
  for (const org of await driveRegistry(env).listGroups()) {
    await enqueueDrive(env, org as DidString, crawlStart());
  }
}

// pollDriveGroups reads every connected group's changes feed.
export async function pollDriveGroups(env: Env): Promise<void> {
  for (const org of await driveRegistry(env).listGroups()) {
    await enqueueDrive(env, org as DidString, pollChanges());
  }
}
