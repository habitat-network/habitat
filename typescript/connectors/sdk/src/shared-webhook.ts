// Webhooks of an app every org shares: Habitat's own Slack app or GitHub
// App sends every org's events to one URL. Each names the source account
// it is about (a Slack team, a GitHub installation), and goes to the groups
// whose connection holds that account. Each such group's connection
// verifies it through pear, which also checks it is about that account, so
// a group only receives events signed for its own connection.

export interface SharedWebhook {
  /** The source account the webhook is about, as it names it; undefined for none. */
  account: string | undefined;
  /** The groups whose connection holds `account`. */
  groups: (account: string) => Promise<string[]>;
  /**
   * Refreshes the route index for groups never asked for their account, so
   * a group running before shared routing shipped is found before its next
   * crawl. Called at most once, when no group holds `account`.
   */
  backfill?: () => Promise<void>;
  /**
   * Verifies the webhook with `group`'s connection and, if valid, turns it
   * into the group's work. Whether it was valid; throws when verification
   * is unavailable.
   */
  deliver: (group: string) => Promise<boolean>;
}

/**
 * Delivers a shared app's webhook to each group it is for. A source turns
 * off a shared app's webhooks after enough failed deliveries, which would
 * cut off every org, so a webhook for no connected group is accepted and
 * dropped. 401 when no group's connection verifies it; 503, so the source
 * retries, when verification was unavailable and nothing was delivered.
 */
export async function routeSharedWebhook(w: SharedWebhook): Promise<Response> {
  if (!w.account) return new Response(null, { status: 200 });
  let groups = await w.groups(w.account);
  if (groups.length === 0 && w.backfill) {
    // A failing backfill must not fail the webhook: the source would
    // disable the shared app for every org.
    try {
      await w.backfill();
      groups = await w.groups(w.account);
    } catch (err) {
      console.error("shared webhook: backfilling routes failed", {
        error: err instanceof Error ? err.message : String(err),
      });
    }
  }
  if (groups.length === 0) return new Response(null, { status: 200 });
  let delivered = 0;
  let unavailable = 0;
  for (const group of groups) {
    try {
      if (await w.deliver(group)) delivered++;
    } catch (err) {
      unavailable++;
      console.error("shared webhook: verification failed", {
        group,
        error: err instanceof Error ? err.message : String(err),
      });
    }
  }
  if (delivered > 0) return new Response(null, { status: 200 });
  if (unavailable > 0) return new Response("verification unavailable", { status: 503 });
  return new Response("bad signature", { status: 401 });
}
