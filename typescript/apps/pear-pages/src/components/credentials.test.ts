import { describe, expect, it } from "vitest";
import {
  actionSummary,
  chosenConnections,
  type CredentialEntry,
} from "./credentials";

function entry(
  provider: string,
  ids: string[],
  state: CredentialEntry["state"] = "ready",
): CredentialEntry {
  return {
    scope: `credential:${provider}`,
    provider,
    providerName: provider,
    actions: ["proxy"],
    state,
    connections: ids.map((id) => ({ id, name: id, account: "" })),
  };
}

describe("chosenConnections", () => {
  it("omits a provider with every connection ticked", () => {
    expect(
      chosenConnections([entry("openai.com", ["c1", "c2"])], {
        "openai.com": ["c1", "c2"],
      }),
    ).toEqual({});
  });

  it("omits a provider the member left untouched", () => {
    expect(chosenConnections([entry("openai.com", ["c1", "c2"])], {})).toEqual(
      {},
    );
  });

  it("lists a strict subset", () => {
    expect(
      chosenConnections(
        [entry("openai.com", ["c1", "c2"]), entry("github.com", ["g1"])],
        { "openai.com": ["c1"], "github.com": ["g1"] },
      ),
    ).toEqual({ "openai.com": ["c1"] });
  });

  it("lists an empty set when nothing is ticked", () => {
    expect(
      chosenConnections([entry("openai.com", ["c1"])], { "openai.com": [] }),
    ).toEqual({ "openai.com": [] });
  });

  it("ignores providers that are not ready", () => {
    expect(
      chosenConnections([entry("openai.com", [], "needsSetup")], {
        "openai.com": [],
      }),
    ).toEqual({});
  });
});

describe("actionSummary", () => {
  it("describes each action and joins them", () => {
    expect(actionSummary(["proxy", "token", "verify"])).toBe(
      "make requests as the org's account, read an access token, verify webhooks",
    );
  });

  it("passes an unknown action through", () => {
    expect(actionSummary(["proxy", "other"])).toBe(
      "make requests as the org's account, other",
    );
  });
});
