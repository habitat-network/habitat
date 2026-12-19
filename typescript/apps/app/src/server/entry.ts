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
import * as reference from "./connectors/reference";
import * as drive from "./connectors/drive";
import * as github from "./connectors/github";
import * as notion from "./connectors/notion";
import * as slack from "./connectors/slack";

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
// The cron that polls Drive and re-reads Notion (wrangler.jsonc); the other
// is the periodic crawl.
const DRIVE_POLL_CRON = "*/5 * * * *";

export default {
  fetch: async (request, env) => {
    const url = new URL(request.url);
    if (isRunRequest(url, env.APP_RUN_DOMAIN)) {
      const runner = await import("./apps/runner");
      return runner.runApp(request, env);
    }
    if (reference.reference.isWebhook(url)) {
      return reference.reference.handleWebhook(request, env);
    }
    if (slack.slack.isWebhook(url)) {
      return slack.slack.handleWebhook(request, env);
    }
    if (github.github.isWebhook(url)) {
      return github.github.handleWebhook(request, env);
    }
    return startEntry.fetch(request);
  },
  queue: async (batch, env) => {
    if (
      !(await reference.reference.handleQueue(batch, env)) &&
      !(await slack.slack.handleQueue(batch, env)) &&
      !(await github.github.handleQueue(batch, env)) &&
      !(await drive.drive.handleQueue(batch, env)) &&
      !(await notion.notion.handleQueue(batch, env))
    ) {
      throw new Error(`no consumer for queue ${batch.queue}`);
    }
  },
  scheduled: async (controller, env) => {
    // The short cron only reads Drive's changes feed and syncs Notion:
    // neither sends the app webhooks.
    await drive.drive.pollGroups(env);
    await notion.notion.pollGroups(env);
    if (controller.cron === DRIVE_POLL_CRON) return;
    await reference.reference.crawlGroups(env);
    await slack.slack.crawlGroups(env);
    await github.github.crawlGroups(env);
    await drive.drive.crawlGroups(env);
  },
} satisfies ExportedHandler<Env>;
