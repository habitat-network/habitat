import { trimTrailingSlashes } from "internal/oauthClient";

// memberConnectUrl is pear's connection page for a member connecting their
// own account to provider in org (owner=member), coming back to returnTo.
// share=1 checks the page's "let <org>'s connectors read with this
// account" box by default, for a provider whose connections can be shared.
// loginHost is where to sign in instead of the provider's usual host, for a
// provider that has several (a Salesforce sandbox's); pear says which it
// allows. Pear checks returnTo against the client's registered redirect URIs, and
// login_hint signs the member in to pear's own session if they aren't.
// See docs/superpowers/specs/2026-12-18-pear-session-and-connection-page-design.md.
export function memberConnectUrl(opts: {
  habitatUrl: string;
  provider: string;
  org: string;
  clientId: string;
  returnTo: string;
  member: string;
  share: boolean;
  loginHost?: string;
}): string {
  const params = new URLSearchParams({
    provider: opts.provider,
    org: opts.org,
    owner: "member",
    ...(opts.share ? { share: "1" } : {}),
    client_id: opts.clientId,
    return_to: opts.returnTo,
    login_hint: opts.member,
    ...(opts.loginHost ? { login_host: opts.loginHost } : {}),
  });
  return `${trimTrailingSlashes(opts.habitatUrl)}/ui/connections/connect?${params}`;
}
