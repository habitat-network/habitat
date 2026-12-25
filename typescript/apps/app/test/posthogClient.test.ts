import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const posthog = vi.hoisted(() => ({
  init: vi.fn(),
  identify: vi.fn(),
  reset: vi.fn(),
}));
vi.mock("posthog-js", () => ({ default: posthog }));

// The client decides whether to initialise PostHog when it is first imported,
// so each test imports it afresh, as a browser would with that key.
async function importClient(key: string) {
  vi.stubEnv("VITE_POSTHOG_KEY", key);
  return import("../src/integrations/posthog/client");
}

const member = { did: "did:plc:alice", handle: "alice.test" };

describe("PostHog client", () => {
  beforeEach(() => {
    vi.resetModules();
    vi.clearAllMocks();
    vi.stubGlobal("window", { location: { origin: "https://app.test" } });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
  });

  it("identifies and resets the member once initialised", async () => {
    const client = await importClient("phc_test");
    client.identifyMember(member);
    client.resetMember();
    expect(posthog.init).toHaveBeenCalledWith("phc_test", expect.anything());
    expect(posthog.identify).toHaveBeenCalledWith("did:plc:alice", {
      handle: "alice.test",
    });
    expect(posthog.reset).toHaveBeenCalledOnce();
  });

  it("never calls PostHog without a key", async () => {
    const client = await importClient("");
    client.identifyMember(member);
    client.resetMember();
    expect(posthog.init).not.toHaveBeenCalled();
    expect(posthog.identify).not.toHaveBeenCalled();
    expect(posthog.reset).not.toHaveBeenCalled();
  });
});
