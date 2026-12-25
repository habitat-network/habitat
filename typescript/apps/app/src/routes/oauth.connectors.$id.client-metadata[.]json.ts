import { createFileRoute } from "@tanstack/react-router";
import { env } from "cloudflare:workers";
import { ALL_CONNECTORS } from "@/server/connectors/catalog";
import { connectorClientMetadata } from "@/server/oauth";

// Each connector's OAuth client_id is its document's URL, as the app's is
// (see oauth.client-metadata[.]json.ts). Served for every connector there
// is, so a session of one the deployment no longer runs can still refresh.
export const Route = createFileRoute(
  "/oauth/connectors/$id/client-metadata.json",
)({
  server: {
    handlers: {
      GET: ({ params }) => {
        const spec = ALL_CONNECTORS.find((c) => c.id === params.id);
        if (!spec) return new Response("not found", { status: 404 });
        return Response.json(connectorClientMetadata(env, spec.id));
      },
    },
  },
});
