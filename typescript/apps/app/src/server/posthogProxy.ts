// Reverse proxy for PostHog, served by the /relay-7f3a/$ route (a zone trace
// rule in terraform/cloudflare keeps it out of traces): the browser
// SDK sends events and loads its lazy bundles from POSTHOG_PROXY_PATH on this
// origin, and this forwards them to PostHog. Follows https://posthog.com/docs/advanced/proxy/cloudflare.
import { env } from "cloudflare:workers";
import { POSTHOG_PROXY_PATH } from "@/lib/posthog";

// posthogHosts derives PostHog's hosts for the project's region from the
// Worker's POSTHOG_HOST var: https://us.i.posthog.com (the default) or
// https://eu.i.posthog.com. Static assets (the toolbar, session replay and
// surveys bundles the SDK lazy-loads) are served from a separate host.
export function posthogHosts() {
  const api = new URL(env.POSTHOG_HOST || "https://us.i.posthog.com").host;
  return {
    api,
    asset: api.replace(".i.posthog.com", "-assets.i.posthog.com"),
    ui: `https://${api.replace(".i.posthog.com", ".posthog.com")}`,
  };
}

export async function proxyPostHog(request: Request): Promise<Response> {
  const url = new URL(request.url);
  const path = url.pathname.slice(POSTHOG_PROXY_PATH.length) || "/";
  const isAsset = path.startsWith("/static/") || path.startsWith("/array/");
  const hosts = posthogHosts();
  const upstream = new URL(
    path + url.search,
    `https://${isAsset ? hosts.asset : hosts.api}`,
  );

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

// forwardHeaders drops this app's session cookie (PostHog never needs it)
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
