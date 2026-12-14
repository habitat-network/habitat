// Where the records explorer is: a space URI, cut off at any of its
// segments.
//
//     at:space/{spaceDid}/{spaceType}/{skey}/{repo}/{collection}/{rkey}
//
// at:space/<did>/<spaceType> is every space of that type, at:space/<did>
// every space of the group, and the full URI one record.

export interface ExplorerPath {
  did: string;
  spaceType?: string;
  skey?: string;
  repo?: string;
  collection?: string;
  rkey?: string;
}

export const EXPLORER_LEVELS = [
  "did",
  "spaceType",
  "skey",
  "repo",
  "collection",
  "rkey",
] as const;

// The prefixes a typed URI may start with: the space form, the same with a
// stray colon, and the older at:// form.
const PREFIXES = ["at:space:/", "at:space/", "at://"];

// parseExplorerUri reads a partial space URI, or a bare DID, as an explorer
// path. It answers with an error message when the input isn't one.
export function parseExplorerUri(
  input: string,
): { path: ExplorerPath } | { error: string } {
  let rest = input.trim();
  if (rest === "") return { error: "Enter a space URI" };
  const prefix = PREFIXES.find((p) => rest.startsWith(p));
  if (prefix) rest = rest.slice(prefix.length);
  // A trailing slash, or a doubled one, adds no segment.
  const segments = rest.split("/").filter((s) => s !== "");
  if (segments.length === 0) return { error: "Enter a space URI" };
  if (segments.length > EXPLORER_LEVELS.length) {
    return { error: "A space URI has at most six segments after at:space/" };
  }
  const [did, spaceType, skey, repo, collection, rkey] = segments;
  if (!did.startsWith("did:")) {
    return { error: `${did} is not a DID` };
  }
  if (repo !== undefined && !repo.startsWith("did:")) {
    return {
      error: `${repo} is not a DID: the segment after the space key is the writer's repo`,
    };
  }
  return {
    path: { did, spaceType, skey, repo, collection, rkey },
  };
}

// formatExplorerUri is path as a (partial) space URI.
export function formatExplorerUri(path: ExplorerPath): string {
  const segments: string[] = [];
  for (const level of EXPLORER_LEVELS) {
    const value = path[level];
    if (value === undefined) break;
    segments.push(value);
  }
  return `at:space/${segments.join("/")}`;
}

// spaceOf is the space URI path is in, once it names one.
export function spaceOf(path: ExplorerPath): string | undefined {
  return path.spaceType !== undefined && path.skey !== undefined
    ? `at:space/${path.did}/${path.spaceType}/${path.skey}`
    : undefined;
}

// truncate is path cut to its first n segments.
export function truncate(path: ExplorerPath, n: number): ExplorerPath {
  const out: ExplorerPath = { did: path.did };
  EXPLORER_LEVELS.slice(1, n).forEach((level) => {
    if (path[level] !== undefined) out[level] = path[level];
  });
  return out;
}
