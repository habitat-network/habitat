// The consent page's "Connected accounts" data: one entry per credential:
// scope an app requested (see credentialConsentEntry in
// internal/oauthserver), and the helpers that turn the member's choices back
// into the POST body.

export type CredentialEntry = {
  scope: string;
  provider: string;
  providerName: string;
  actions: string[];
  state: "ready" | "needsSetup" | "needsManager" | "unavailable";
  note?: string;
  connections: { id: string; name: string; account: string }[];
  /** The app may also read with members' own accounts they share. */
  membersShare?: boolean;
  connect?: {
    kind: "form" | "redirect";
    fields?: {
      name: string;
      label: string;
      secret: boolean;
      optional: boolean;
    }[];
  };
};

// providerLabel is the name to show for an entry's provider: its display name,
// or its ID when pear has none.
export function providerLabel(entry: CredentialEntry): string {
  return entry.providerName || entry.provider;
}

// connectionLabel is the name to show for a connection: the vendor account it
// signed in as, or its own name when the provider reports none.
export function connectionLabel(c: { name: string; account: string }): string {
  return c.account || c.name;
}

// CredentialError is a failed in-place connect, shown under its provider.
export type CredentialError = { provider: string; message: string };

// chosenConnections is the consent POST's credentials map: for each ready
// provider whose ticked set is a strict subset of its connections, or empty,
// the ticked IDs. A provider with every connection ticked (or untouched) is
// left out, which the server reads as the scope as requested.
export function chosenConnections(
  entries: CredentialEntry[],
  ticked: Record<string, string[]>,
): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const e of entries) {
    if (e.state !== "ready" || !e.connections.length) continue;
    const chosen = ticked[e.provider];
    if (!chosen) continue;
    const ids = e.connections
      .map((c) => c.id)
      .filter((id) => chosen.includes(id));
    if (ids.length < e.connections.length) out[e.provider] = ids;
  }
  return out;
}

const ACTION_SUMMARIES: Record<string, string> = {
  proxy: "make requests as the org's account",
  token: "read an access token",
  verify: "verify webhooks",
};

// actionSummary says what an app may do with a credential, in the words the
// consent page uses.
export function actionSummary(actions: string[]): string {
  return actions.map((a) => ACTION_SUMMARIES[a] ?? a).join(", ");
}
