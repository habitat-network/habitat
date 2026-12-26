import { describe, expect, it } from "vitest";
import {
  clientPageUrl,
  connectionPageUrl,
  readConnectionResult,
} from "./connectionPage";

const session = {
  serverUrl: "https://pear.example",
  clientId: "https://app.example/client-metadata.json?v=1&x=2",
  did: "did:plc:alice",
};
const link = {
  provider: "google-drive",
  org: "did:plc:org",
  owner: "member" as const,
  returnTo: "https://app.example/back?tab=a b&c=d#top",
};

describe("connectionPageUrl", () => {
  it("links to the connect page with every hint", () => {
    const url = new URL(connectionPageUrl(link, session));
    expect(url.origin + url.pathname).toBe(
      "https://pear.example/ui/connections/connect",
    );
    expect([...url.searchParams]).toEqual([
      ["provider", "google-drive"],
      ["org", "did:plc:org"],
      ["owner", "member"],
      ["client_id", session.clientId],
      ["return_to", link.returnTo],
      ["login_hint", "did:plc:alice"],
    ]);
  });

  it("encodes each value", () => {
    const url = connectionPageUrl(link, session);
    expect(url).toContain(
      "client_id=https%3A%2F%2Fapp.example%2Fclient-metadata.json%3Fv%3D1%26x%3D2",
    );
    expect(url).toContain(
      "return_to=https%3A%2F%2Fapp.example%2Fback%3Ftab%3Da+b%26c%3Dd%23top",
    );
    expect(url).toContain("org=did%3Aplc%3Aorg");
  });

  it("names the connection to reconnect", () => {
    const url = new URL(
      connectionPageUrl(
        { ...link, owner: "org", reconnect: "conn-1" },
        session,
      ),
    );
    expect(url.searchParams.get("owner")).toBe("org");
    expect(url.searchParams.get("reconnect")).toBe("conn-1");
  });

  it("asks to share, and to sign in at another host, only when told to", () => {
    const params = (extra: { share?: boolean; loginHost?: string }) =>
      new URL(connectionPageUrl({ ...link, ...extra }, session)).searchParams;
    const both = params({ share: true, loginHost: "test.salesforce.com" });
    expect(both.get("share")).toBe("1");
    expect(both.get("login_host")).toBe("test.salesforce.com");
    const neither = params({ share: false });
    expect(neither.has("share")).toBe(false);
    expect(neither.has("login_host")).toBe(false);
  });
});

describe("clientPageUrl", () => {
  it("links to the client page, which has no owner", () => {
    const url = new URL(clientPageUrl(link, session));
    expect(url.origin + url.pathname).toBe(
      "https://pear.example/ui/connections/client",
    );
    expect([...url.searchParams]).toEqual([
      ["provider", "google-drive"],
      ["org", "did:plc:org"],
      ["client_id", session.clientId],
      ["return_to", link.returnTo],
      ["login_hint", "did:plc:alice"],
    ]);
  });
});

describe("readConnectionResult", () => {
  it("reads a new connection", () => {
    expect(
      readConnectionResult("?tab=a&connection=conn-1&provider=google-drive"),
    ).toEqual({ connection: "conn-1", provider: "google-drive" });
  });

  it("reads a saved client", () => {
    expect(readConnectionResult("?tab=a&provider=google-drive")).toEqual({
      provider: "google-drive",
    });
  });

  it.each(["cancelled", "denied", "expired", "failed"])(
    "reads the %s error",
    (error) => {
      expect(readConnectionResult(`?tab=a&error=${error}`)).toEqual({ error });
    },
  );

  it("never passes an unknown error through", () => {
    for (const search of ["?error=%3Cscript%3E", "?error=", "?error=Denied"]) {
      expect(readConnectionResult(search)).toEqual({ error: "failed" });
    }
  });

  it("finds nothing pear didn't add", () => {
    expect(readConnectionResult("")).toBeUndefined();
    expect(readConnectionResult("?tab=a")).toBeUndefined();
    expect(readConnectionResult("?connection=conn-1")).toBeUndefined();
  });
});
