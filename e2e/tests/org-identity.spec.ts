import { test, expect } from "../harness/fixtures";

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS,
  "needs the compose test bed (serves the app and the PDS)",
);

test.describe.configure({ timeout: 90_000 });

test.afterEach(async ({ accounts }) => {
  if (test.info().status !== test.info().expectedStatus)
    await accounts.attachScreenshots();
});

// Covers the identity half of the old Go TestMintThenLookup: an org created
// in the app gets a DID that resolves to a DID document through pear's
// host-routed endpoint.
test("a new org's DID resolves to its DID document", async ({
  api,
  createOrg,
}) => {
  const org = await createOrg();

  const didHost = org.did.replace("did:web:", "");
  const res = await api.getAsHost(didHost, "/.well-known/did.json");
  expect(res.status).toBe(200);
  expect(res.headers.get("content-type")).toBe("application/did+ld+json");
  expect((await res.json()).id).toBe(org.did);
});
