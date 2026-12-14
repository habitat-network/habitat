import { writeFile, mkdir } from "node:fs/promises";
import { resolve, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import fg from "fast-glob";
import { calculateTag, loadLexicon } from "./lib/utils.ts";
import {
  convertArray,
  convertObject,
  convertProcedure,
  convertQuery,
  convertRecord,
  convertString,
  convertToken,
} from "./lib/converters/mod.ts";

import type { OpenAPIV3_1 } from "openapi-types";

const __dirname = dirname(fileURLToPath(import.meta.url));

const lexiconPaths = (
  await fg(
    [
      "../../lexicons/network/**/*.json",
      // The permissioned-data proposal's official NSIDs (proposal 0016),
      // served by pear alongside the network.habitat.space aliases.
      "../../lexicons/com/atproto/{space,memberspace}/**/*.json",
      // Referenced by com.atproto.space.createSpace's policy union.
      "../../lexicons/com/atproto/{personalspace,managedspace}/policy.json",
      // Webhooks an app implements and pear calls, not endpoints pear serves.
      "!../../lexicons/com/atproto/space/confirmRegistration.json",
      "!../../lexicons/com/atproto/space/notifySpaceUpdate.json",
      // In the proposal but not implemented by pear yet.
      "!../../lexicons/com/atproto/space/listBlobs.json",
      // Org provisioning for email-domain sign-in is internal and not part of
      // the public API reference.
      "!../../lexicons/network/habitat/emaildomain/**/*.json",
      "!../../lexicons/network/habitat/collections/**/*.json",
      "!../../lexicons/network/habitat/clique.json",
      "!../../lexicons/network/habitat/clique/**/*.json",
      "!../../lexicons/network/habitat/permissions/**/*.json",
      // The rest of network.habitat.repo.* is tied to the deprecated
      // clique-based permissioned repo; getBlob and uploadBlob are still
      // in use and stay included.
      "!../../lexicons/network/habitat/repo/createRecord.json",
      "!../../lexicons/network/habitat/repo/deleteRecord.json",
      "!../../lexicons/network/habitat/repo/describeRepo.json",
      "!../../lexicons/network/habitat/repo/getRecord.json",
      "!../../lexicons/network/habitat/repo/listRecords.json",
      "!../../lexicons/network/habitat/repo/putRecord.json",
      "!../../lexicons/network/habitat/grantee.json",
    ],
    { cwd: __dirname, absolute: true },
  )
).sort();

const paths: OpenAPIV3_1.PathsObject = {};
const components: OpenAPIV3_1.ComponentsObject = {
  schemas: {},
  securitySchemes: {
    Bearer: {
      type: "http",
      scheme: "bearer",
    },
  },
};
const tagNames = new Set<string>();

for (const lexiconPath of lexiconPaths) {
  const doc = await loadLexicon(lexiconPath);

  const id = doc.id;
  const defs = doc.defs;

  // Permission-set lexicons describe OAuth scopes, not API surface: they
  // contribute no endpoints or schemas, so skip them entirely rather than
  // leaving an empty tag behind.
  if (Object.values(defs).every((def) => def.type === "permission-set")) {
    continue;
  }

  console.info(id);
  tagNames.add(calculateTag(id));

  for (const [name, def] of Object.entries(defs)) {
    const identifier = name === "main" ? id : `${id}.${name}`;

    switch (def.type) {
      case "array":
        components.schemas![identifier] = convertArray(id, name, def);
        break;
      case "object":
        components.schemas![identifier] = convertObject(id, name, def);
        break;
      case "procedure": {
        const post = await convertProcedure(id, name, def);

        if (post) {
          // @ts-ignore FIXME: Also confused about ArraySchemaObject
          paths[`/${id}`] = { post };
        }
        break;
      }
      case "query": {
        const get = await convertQuery(id, name, def);

        if (get) {
          // @ts-ignore FIXME: Also confused about ArraySchemaObject
          paths[`/${id}`] = { get };
        }
        break;
      }
      case "record":
        components.schemas![identifier] = convertRecord(id, name, def);
        break;
      case "string":
        components.schemas![identifier] = convertString(id, name, def);
        break;
      case "subscription":
        // No way to represent this in OpenAPI
        break;
      case "permission-set":
        // Permission sets describe OAuth scopes, not endpoints or schemas
        break;
      case "space":
        // Space-type declarations aren't endpoints or schemas
        break;
      case "token":
        components.schemas![identifier] = convertToken(id, name, def);
        break;
      default:
        throw new Error(`Unknown type: ${def.type}`);
    }
  }
}

const api: OpenAPIV3_1.Document = {
  openapi: "3.1.0",
  info: {
    title: "Habitat API",
    summary: "OpenAPI spec generated from Habitat's AT Protocol lexicons.",
    description:
      "Welcome to the Habitat API reference! We are currently under development and our API may make breaking changes without notice. Stay tuned [@habitat.network](https://bsky.app/profile/habitat.network) on Bluesky and [habitat.leaflet.pub](https://habitat.leaflet.pub) for future formal releases.",
    version: "0.0.0",
    license: {
      name: "MIT License",
      identifier: "MIT",
    },
  },
  servers: [
    {
      url: "https://pear.habitat.network/xrpc/", // TODO: should this be hitting dev server locally for generation from a given branch?
      description: "Habitat XRPC server",
    },
  ],
  paths,
  components,
  tags: Array.from(tagNames).map((name) => ({ name })),
};

const specDir = resolve(__dirname, "spec");
await mkdir(specDir, { recursive: true });
await writeFile(
  resolve(specDir, "api.json"),
  JSON.stringify(api, null, 2) + "\n",
);
console.info("Wrote spec/api.json");
