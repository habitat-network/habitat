// What pear's connection page sends back to the connectors page: the
// connection it made (connection, provider), or why it couldn't (error).
export interface ConnectReturn {
  connection?: string;
  provider?: string;
  error?: string;
}

// returnFrom is how connecting provider went, or undefined when the answer
// is none, or another connector's. With an error pear does not say whose it
// is: a connector's return address names its provider, and one that names
// none is Notion's.
export function returnFrom(
  returned: ConnectReturn | undefined,
  provider: string,
): { error: string | undefined } | undefined {
  if (!returned?.connection && !returned?.error) return undefined;
  if ((returned.provider ?? "notion.com") !== provider) return undefined;
  return { error: returned.error };
}
