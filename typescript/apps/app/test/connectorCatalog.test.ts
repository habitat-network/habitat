import { describe, expect, it } from "vitest";
import {
  connectorScopes,
  covers,
  enabledConnectors,
  grantedCredentials,
  keepPrevious,
} from "@/server/connectors/catalog";

const slack = enabledConnectors("slack")[0]!;
const both = enabledConnectors("slack, reference");

describe("enabledConnectors", () => {
  it("reads the list, ignoring blanks and unknown names", () => {
    expect(
      enabledConnectors(" slack ,, nope,reference").map((c) => c.id),
    ).toEqual(["slack", "reference"]);
    expect(enabledConnectors("")).toEqual([]);
  });

  it("asks GitHub for its own App's installation through github.com", () => {
    expect(connectorScopes(enabledConnectors("github"))).toEqual([
      "credential:github.com?action=proxy&action=verify",
    ]);
  });

  it("asks Drive only to proxy: its changes are polled", () => {
    expect(connectorScopes(enabledConnectors("drive"))).toEqual([
      "credential:drive.google.com?action=proxy",
    ]);
  });

  it("lists Gong, and asks it only to proxy: it is polled", () => {
    const [gong] = enabledConnectors("gong");
    expect(gong).toEqual({
      id: "gong",
      name: "Gong",
      provider: "gong.io",
      actions: ["proxy"],
    });
    expect(connectorScopes([gong!])).toEqual([
      "credential:gong.io?action=proxy",
    ]);
  });
});

describe("the Salesforce connector in the catalog", () => {
  it("asks only to proxy, and reads with members' connections", () => {
    const [salesforce] = enabledConnectors("salesforce");
    expect(salesforce).toEqual({
      id: "salesforce",
      name: "Salesforce",
      provider: "salesforce.com",
      actions: ["proxy"],
      memberConnections: true,
    });
    expect(connectorScopes([salesforce!])).toEqual([
      "credential:salesforce.com?action=proxy",
    ]);
  });
});

describe("connectorScopes", () => {
  it("asks for each connector's provider and actions", () => {
    expect(connectorScopes(both)).toEqual([
      "credential:slack.com?action=proxy&action=verify",
      "credential:fakechat.test?action=proxy&action=verify",
    ]);
  });
});

describe("grantedCredentials", () => {
  it("joins the actions granted for a provider, in one entry or several", () => {
    const granted = grantedCredentials(
      "atproto credential:slack.com?action=proxy rpc:x?aud=* credential:slack.com?action=verify&connection=c1",
    );
    expect(granted.get("slack.com")).toEqual(new Set(["proxy", "verify"]));
  });

  it("treats a credential scope with no action as proxy", () => {
    expect(grantedCredentials("credential:slack.com").get("slack.com")).toEqual(
      new Set(["proxy"]),
    );
  });

  it("is empty for a scope with no credential entries", () => {
    expect(grantedCredentials("atproto include:x").size).toBe(0);
    expect(grantedCredentials(undefined).size).toBe(0);
  });
});

describe("covers", () => {
  it("needs every action the connector asks for", () => {
    expect(
      covers("credential:slack.com?action=proxy&action=verify", slack),
    ).toBe(true);
    expect(covers("credential:slack.com?action=proxy", slack)).toBe(false);
    expect(
      covers("credential:fakechat.test?action=proxy&action=verify", slack),
    ).toBe(false);
  });
});

describe("keepPrevious", () => {
  const full =
    "atproto credential:slack.com?action=proxy&action=verify credential:fakechat.test?action=proxy&action=verify";

  it("keeps a session that runs a connector the new one can't", () => {
    expect(
      keepPrevious(
        full,
        "atproto credential:slack.com?action=proxy&action=verify",
        both,
      ),
    ).toEqual(["reference"]);
  });

  it("replaces it when the new one runs at least as much", () => {
    expect(keepPrevious(full, full, both)).toEqual([]);
    expect(keepPrevious("atproto", full, both)).toEqual([]);
    expect(keepPrevious(undefined, "atproto", both)).toEqual([]);
  });
});
