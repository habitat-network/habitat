import type { ConnectionResult } from "internal/connectionPage";

// What pear's connection page puts on the URL of the connectors page when it
// sends a member back: the connection it made, or why it couldn't. connector
// is the page's own, from the return address, as an error doesn't say whose it
// is.
export interface ConnectReturn {
  connector?: string;
  connection?: string;
  error?: string;
}

// What a member is told when pear sends them back without a connection.
// Cancelling is their own doing, so it says nothing.
export const CONNECT_ERRORS: Record<
  Exclude<Extract<ConnectionResult, { error: string }>["error"], "cancelled">,
  string
> = {
  denied: "The connection was refused.",
  expired: "That sign-in expired. Try connecting again.",
  failed: "Something went wrong. Try connecting again.",
};

export type ConnectOutcome =
  { status: "connected" | "cancelled" } | { status: "failed"; message: string };

// returnFrom is how connecting connector's account went, or undefined when
// nobody comes back from that. Anyone can write the URL, so what it says is
// never shown.
export function returnFrom(
  returned: ConnectReturn | undefined,
  connector: string,
): ConnectOutcome | undefined {
  if (returned?.connector !== connector) return undefined;
  if (returned.error === undefined) {
    return returned.connection ? { status: "connected" } : undefined;
  }
  if (returned.error === "cancelled") return { status: "cancelled" };
  const message = Object.entries(CONNECT_ERRORS).find(
    ([code]) => code === returned.error,
  )?.[1];
  return { status: "failed", message: message ?? CONNECT_ERRORS.failed };
}
