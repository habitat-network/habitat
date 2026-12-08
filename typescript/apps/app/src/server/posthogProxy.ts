// Reverse proxy for PostHog: the browser SDK sends events and loads its lazy
// bundles from POSTHOG_PROXY_PATH on this origin, and this forwards them to
// PostHog. Follows https://posthog.com/docs/advanced/proxy/cloudflare.
import {
  POSTHOG_API_HOST,
  POSTHOG_ASSET_HOST,
  POSTHOG_PROXY_PATH,
} from "@/lib/posthog";

export function isPostHogRequest(url: URL): boolean {
  return (
    url.pathname === POSTHOG_PROXY_PATH ||
    url.pathname.startsWith(`${POSTHOG_PROXY_PATH}/`)
  );
}

export async function proxyPostHog(request: Request): Promise<Response> {
  const url = new URL(request.url);
  const path = url.pathname.slice(POSTHOG_PROXY_PATH.length) || "/";
  const isAsset = path.startsWith("/static/") || path.startsWith("/array/");
  const upstream = new URL(
    path + url.search,
    `https://${isAsset ? POSTHOG_ASSET_HOST : POSTHOG_API_HOST}`,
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
