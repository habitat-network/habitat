// Worker entry point, pointed to by wrangler.jsonc's `main`.
//
// `@tanstack/react-start/server-entry` is itself a valid Workers module, but
// a Workers module's Durable Object bindings must name classes exported by
// that same entry module, and a package export can't be extended with our
// own exports. So this file builds its own default export around Start's
// handler and adds DocRoom, UserHost and GroupHost beside it.
import startEntry from "@tanstack/react-start/server-entry";
import { isRunRequest } from "@/lib/apps";
import { withServerFnRoot } from "./serverFnSpan";

export { DocRoom } from "./docs/rooms/docRoom";
export { GroupHost } from "./hosts/groupHost";
export { UserHost } from "./hosts/userHost";

// Requests to the run domain are Apps (src/server/apps/runner.ts), never
// the Habitat app: each app is answered by its own code, on its own origin.
// A server function call's trace is named after the function
// (./serverFnSpan.ts).
export default {
  fetch: (request, env) => {
    const url = new URL(request.url);
    return isRunRequest(url, env.APP_RUN_DOMAIN)
      ? import("./apps/runner").then((runner) => runner.runApp(request, env))
      : withServerFnRoot(request, url, () => startEntry.fetch(request));
  },
} satisfies ExportedHandler<Env>;
