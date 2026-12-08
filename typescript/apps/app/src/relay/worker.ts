// The relay Worker: PostHog's reverse proxy, following
// https://posthog.com/docs/advanced/proxy/cloudflare. The browser SDK sends
// events and loads its lazy bundles from POSTHOG_PROXY_PATH on the app's own
// origin, so tracker blockers don't see a PostHog domain, and this forwards
// them to PostHog.
//
// It is its own Worker (wrangler.relay.jsonc), not a route in the app, so
// that PostHog traffic stays out of the app Worker's traces: Cloudflare can
// only sample traces per Worker, not per path. Deploy with
// `pnpm deploy:relay`.
import { POSTHOG_PROXY_PATH } from "./path";

interface RelayEnv {
  // PostHog's ingestion host for the project's region: us.i.posthog.com or
  // eu.i.posthog.com. Must match the app's VITE_POSTHOG_HOST.
  POSTHOG_API_HOST: string;
}

export default {
  fetch: (request, env) => proxyPostHog(request, env.POSTHOG_API_HOST),
} satisfies ExportedHandler<RelayEnv>;

export async function proxyPostHog(
  request: Request,
  apiHost: string,
): Promise<Response> {
  const url = new URL(request.url);
  if (!url.pathname.startsWith(`${POSTHOG_PROXY_PATH}/`)) {
    return new Response("Not found", { status: 404 });
  }
  const path = url.pathname.slice(POSTHOG_PROXY_PATH.length);
  const isAsset = path.startsWith("/static/") || path.startsWith("/array/");
  // The region's static assets (the toolbar, session replay and surveys
  // bundles) are served from a separate host.
  const host = isAsset
    ? apiHost.replace(".i.posthog.com", "-assets.i.posthog.com")
    : apiHost;
  const upstream = new URL(path + url.search, `https://${host}`);

  // Static bundles are cached at Cloudflare's edge like any static file.
  if (isAsset) return fetch(upstream, { headers: forwardHeaders(request) });

  return fetch(upstream, {
    method: request.method,
    headers: forwardHeaders(request),
    body:
      request.method === "GET" || request.method === "HEAD"
        ? undefined
        : await request.arrayBuffer(),
    redirect: "manual",
  });
}

// forwardHeaders drops the app's session cookie (PostHog never needs it)
// and any Authorization header that isn't a PostHog key, and passes on the
// visitor's IP so PostHog's GeoIP sees the member, not Cloudflare.
function forwardHeaders(request: Request): Headers {
  const headers = new Headers(request.headers);
  headers.delete("cookie");
  headers.delete("host");
  const auth = headers.get("authorization");
  if (auth && !/^Bearer ph[csx]_/.test(auth)) headers.delete("authorization");
  const ip = request.headers.get("cf-connecting-ip");
  if (ip) headers.set("x-forwarded-for", ip);
  return headers;
}
