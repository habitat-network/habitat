// Client for pear's memory share endpoints (internal/memory/sharehttp). The
// page is served by pear, so the session cookie is same-origin.

export type ShareOrg = { did: string; name: string };
export type ShareDraft = { title: string; content: string };
export type ShareMember = {
  did: string;
  handle: string;
  displayName?: string;
  avatar?: string;
};

export type ShareLoad =
  | {
      kind: "pending";
      draft: ShareDraft;
      org: ShareOrg;
      members: ShareMember[];
    }
  | { kind: "committed"; org: ShareOrg }
  | { kind: "expired" }
  | { kind: "forbidden" };

export type Audience =
  | { kind: "everyone" }
  | { kind: "private" }
  | { kind: "members"; members: string[] };

// What a save came to. "unauthorized" is a session that expired since the
// page loaded; "invalid" is a rejected audience (the server does not say
// whom); "conflict" is a save already in flight.
export type CommitResult =
  | { kind: "saved" }
  | { kind: "conflict" }
  | { kind: "expired" }
  | { kind: "forbidden" }
  | { kind: "unauthorized" }
  | { kind: "invalid" };

const PATH = "/ui-api/memory/share";
const JSON_HEADERS = { "content-type": "application/json" };

type GetBody = {
  status: "pending" | "committed";
  draft?: ShareDraft;
  org: ShareOrg;
  members?: ShareMember[];
};

// Resolves the stage's state. Throws when it cannot be read for any other
// reason (including a lapsed session, which the route loader guards against).
export async function fetchShare(id: string): Promise<ShareLoad> {
  const res = await fetch(`${PATH}?id=${encodeURIComponent(id)}`, {
    headers: { accept: "application/json" },
  });
  if (res.status === 404) return { kind: "expired" };
  if (res.status === 403) return { kind: "forbidden" };
  if (!res.ok) throw new Error(`failed to load memory: ${res.status}`);
  const body = (await res.json()) as GetBody;
  if (body.status === "committed") return { kind: "committed", org: body.org };
  return {
    kind: "pending",
    draft: body.draft ?? { title: "", content: "" },
    org: body.org,
    members: body.members ?? [],
  };
}

// Saves the stage for audience. The server rejects "members" on any other
// kind, so only the members kind carries them.
export async function commitShare(
  id: string,
  audience: Audience,
): Promise<CommitResult> {
  const res = await fetch(PATH, {
    method: "POST",
    headers: JSON_HEADERS,
    body: JSON.stringify({ id, audience }),
  });
  if (res.ok) return { kind: "saved" };
  switch (res.status) {
    case 400:
      return { kind: "invalid" };
    case 401:
      return { kind: "unauthorized" };
    case 403:
      return { kind: "forbidden" };
    case 404:
      return { kind: "expired" };
    case 409:
      return { kind: "conflict" };
    default:
      throw new Error(`failed to save memory: ${res.status}`);
  }
}

// Discards the stage.
export async function cancelShare(id: string): Promise<void> {
  const res = await fetch(`${PATH}/cancel`, {
    method: "POST",
    headers: JSON_HEADERS,
    body: JSON.stringify({ id }),
  });
  // An expired stage is as discarded as it can be.
  if (!res.ok && res.status !== 404) {
    throw new Error(`failed to cancel memory: ${res.status}`);
  }
}
