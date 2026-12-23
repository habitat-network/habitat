// Worker entry point, pointed to by wrangler.jsonc's `main`.
//
// `@tanstack/react-start/server-entry` is itself a valid Workers module, but
// a Workers module's Durable Object bindings must name classes exported by
// that same entry module, and a package export can't be extended with our
// own exports. So this file builds its own default export around Start's
// handler and adds DocRoom, UserHost and GroupHost beside it.
import startEntry from "@tanstack/react-start/server-entry";
import { isRunRequest } from "@/lib/apps";

export { DocRoom } from "./docs/rooms/docRoom";
import { HOSTED, runCron } from "./connectors/host";

export {
  ReferenceConnectorGroup,
  ReferenceConnectorRegistry,
} from "./connectors/reference";
export {
  DriveConnectorGroup,
  DriveConnectorRegistry,
} from "./connectors/drive";
export {
  NotionConnectorGroup,
  NotionConnectorRegistry,
} from "./connectors/notion";
export { GongConnectorGroup, GongConnectorRegistry } from "./connectors/gong";
export {
  SalesforceConnectorGroup,
  SalesforceConnectorRegistry,
} from "./connectors/salesforce";
export {
  GitHubConnectorGroup,
  GitHubConnectorRegistry,
} from "./connectors/github";
export {
  SlackConnectorGroup,
  SlackConnectorRegistry,
} from "./connectors/slack";
export { GroupHost } from "./hosts/groupHost";
export { UserHost } from "./hosts/userHost";

// Requests to the run domain are Apps (src/server/apps/runner.ts), never
// the Habitat app: each app is answered by its own code, on its own origin.
// Source webhooks for the connectors the app hosts (src/server/connectors/)
// are answered before Start sees them: they carry no session.
// The cron that polls Drive, Gong and Salesforce and re-reads Notion
// (wrangler.jsonc); the other is the periodic crawl.
const POLL_CRON = "*/5 * * * *";

export default {
  fetch: async (request, env) => {
    const url = new URL(request.url);
    if (isRunRequest(url, env.APP_RUN_DOMAIN)) {
      const runner = await import("./apps/runner");
      return runner.runApp(request, env);
    }
    if (url.pathname.startsWith("/connectors/")) {
      for (const load of Object.values(HOSTED)) {
        const hosted = await load();
        if (hosted.isWebhook(url)) return hosted.handleWebhook(request, env);
      }
    }
    return startEntry.fetch(request);
  },
  queue: async (batch, env) => {
    for (const load of Object.values(HOSTED)) {
      if (await (await load()).handleQueue(batch, env)) return;
    }
    throw new Error(`no consumer for queue ${batch.queue}`);
  },
  scheduled: async (controller, env) => {
    // The short cron only reads Drive's changes feed and syncs Notion, Gong
    // and Salesforce: none of them sends the app webhooks.
    const hosted = await Promise.all(Object.values(HOSTED).map((l) => l()));
    await runCron(hosted, env, { crawl: controller.cron !== POLL_CRON });
  },
} satisfies ExportedHandler<Env>;
