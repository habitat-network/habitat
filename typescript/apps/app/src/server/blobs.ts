import { SpaceRef, type DidString } from "@atproto/syntax";
import { createSpaceReader } from "internal/spaceSync";
import { createHabitatClient } from "./habitatClient";
import { createOAuthClient } from "./oauth";

// getSpaceBlob reads a blob (a doc's crdt state, an uploaded file, an app's
// code) out of a space as the space's authority: the group, whose OAuth
// session the app holds once an admin has connected it. The group can read
// every space it owns, so no member's access is needed. The app keeps no
// copy of the bytes.
//
// A blob a member on another PDS wrote lives on that PDS, which serves it
// to a space credential; pear only has the blobs of repos it hosts. So pear
// is asked first, and when it doesn't have the blob the repo's own host is.
export async function getSpaceBlob(
  env: Env,
  space: string,
  repo: DidString,
  cid: string,
): Promise<Uint8Array> {
  const authority = SpaceRef.parse(space).spaceDid;
  const client = createHabitatClient(env, authority);
  try {
    return await client.getBlob(space, repo, cid);
  } catch (err) {
    if ((err as { status?: unknown } | null)?.status !== 404) throw err;
    if (repo === authority) throw err;
    const reader = createSpaceReader({
      identityResolver: createOAuthClient(env).identityResolver,
      delegation: {
        issue: (s) =>
          client
            .call<{
              token: string;
            }>("com.atproto.space.getDelegationToken", "GET", { space: s })
            .then((r) => r.token),
      },
      requestRetries: 0,
    });
    try {
      return await reader.getBlob(space, repo, cid);
    } finally {
      await reader.dispose();
    }
  }
}
