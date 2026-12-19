import type { DidString } from "@atproto/syntax";
import {
  ConnectorRegistry,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import {
  crawlStart,
  DriveClient,
  driveConnector,
  pollChanges,
  type DirectoryUser,
  type DriveBody,
} from "@habitat-network/connector-drive";
import { AppConnectorGroup, hostConnector } from "./host";

export {
  crawlStart as driveCrawlStart,
  identitiesSet as driveIdentitiesSet,
  pollChanges as drivePollChanges,
} from "@habitat-network/connector-drive";

// The Google Drive connector (typescript/connectors/drive), hosted in this
// Worker (./host.ts): the admin's Google token and the org's OAuth client
// secret stay in pear. Drive has no webhook a Worker can take without
// renewing a watch channel each week, so the connector polls Drive's
// changes feed on a short cron, and crawls everything on the long one.

export class DriveConnectorGroup extends AppConnectorGroup {}

export class DriveConnectorRegistry extends ConnectorRegistry<Env> {}

export const drive = hostConnector<DriveBody>({
  id: "drive",
  connector: () => driveConnector,
  group: (env) => env.DRIVE_CONNECTOR,
  registry: (env) => env.DRIVE_CONNECTOR_REGISTRY,
  queues: (env) =>
    ({
      access: env.DRIVE_CONNECTOR_ACCESS,
      content: env.DRIVE_CONNECTOR_CONTENT,
    }) as LaneQueues<DriveBody>,
  queueNames: ["connector-drive-access", "connector-drive-content"],
  crawlStart,
  poll: pollChanges,
});

export const driveGroup = drive.groupOf;
export const driveRegistry = drive.registryOf;
export const enqueueDrive = drive.enqueue;

// listDriveUsers lists the Workspace account's users through pear's proxy,
// for linking them to members: Drive names a user by email.
export async function listDriveUsers(
  env: Env,
  org: DidString,
): Promise<DirectoryUser[]> {
  const users = await new DriveClient(drive.sourceFetch(env, org)).allUsers();
  return users.filter((u) => !u.suspended);
}
