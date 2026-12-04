import { env, runInDurableObject } from "cloudflare:test";
import { beforeEach, expect, it, vi } from "vitest";
import * as Y from "yjs";
import type { DocRoom } from "../src/server/docs/rooms/docRoom";
import { runAlarmNow } from "./docRoomAlarm";

vi.mock("../src/server/oauth", () => import("./fakeOAuth"));
import { getDb, docByUri, upsertDoc } from "../src/db";

const URI = "at:space/did:web:alice.example/network.habitat.docs/pub";

// pear's answer to a putRecord.
const PUT = {
  uri: `${URI}/did:web:alice.example/network.habitat.docs.crdt/self`,
  cid: "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm",
};

const fetchMock = vi.fn();
beforeEach(async () => {
  fetchMock.mockReset();
  fetchMock.mockImplementation(async (url: unknown) =>
    Response.json(
      String(url).includes("uploadBlob")
        ? {
            blob: {
              $type: "blob",
              ref: {
                $link:
                  "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku",
              },
              mimeType: "application/octet-stream",
              size: 1,
            },
          }
        : PUT,
    ),
  );
  vi.stubGlobal("fetch", fetchMock);
  await env.DB.exec("DELETE FROM docs");
});

// renderDoc walks ydoc.getXmlFragment("default") (see src/render.ts), which
// is what TipTap's Collaboration extension writes into. A getText() fixture
// would leave that fragment empty and the title would always be "Untitled",
// so the fixture must build the XML fragment renderDoc actually reads.
function headingUpdate(text: string): Uint8Array {
  const d = new Y.Doc();
  const heading = new Y.XmlElement("heading");
  heading.setAttribute("level", "1");
  heading.insert(0, [new Y.XmlText(text)]);
  d.getXmlFragment("default").insert(0, [heading]);
  return Y.encodeStateAsUpdateV2(d);
}

it("republishes crdt and markdown under the owner's repo", async () => {
  const stub = env.DOC.get(env.DOC.idFromName(URI));
  await runInDurableObject(stub, (r: DocRoom) =>
    r.applyEdit(
      { spaceUri: URI, ownerDid: "did:web:alice.example" },
      "did:web:bob.example",
      headingUpdate("Title"),
    ),
  );
  await runAlarmNow(stub);
  const puts = fetchMock.mock.calls
    .filter((c) => String(c[0]).includes("space.putRecord"))
    .map(
      (c) =>
        JSON.parse(bodyText(c[1].body)) as {
          space: string;
          repo: string;
          collection: string;
        },
    );
  const ownerPuts = puts.filter(
    (p) => p.space === URI && p.repo === "did:web:alice.example",
  );
  expect(ownerPuts.map((p) => p.collection).sort()).toEqual([
    "network.habitat.docs.crdt",
    "network.habitat.docs.markdown",
  ]);
});

it("skips republish when the owner is unknown", async () => {
  const uri = URI + "-2";
  const stub = env.DOC.get(env.DOC.idFromName(uri));
  await runInDurableObject(stub, (r: DocRoom) =>
    r.applyEdit({ spaceUri: uri }, "did:web:bob.example", headingUpdate("x")),
  );
  await runAlarmNow(stub);
  const repos = fetchMock.mock.calls
    .filter((c) => String(c[0]).includes("space.putRecord"))
    .map(
      (c) => JSON.parse(bodyText(c[1].body)) as { space: string; repo: string },
    )
    .filter((body) => body.space === uri)
    .map((body) => body.repo);
  expect(repos).toEqual(["did:web:bob.example"]);
});

it("writes the rendered title back to the D1 index", async () => {
  const uri = URI + "-3";
  await upsertDoc(getDb(env), {
    spaceUri: uri,
    docId: uri,
    ownerDid: "did:web:alice.example",
    title: "Untitled",
  });
  const stub = env.DOC.get(env.DOC.idFromName(uri));
  await runInDurableObject(stub, (r: DocRoom) =>
    r.applyEdit(
      { spaceUri: uri, ownerDid: "did:web:alice.example" },
      "did:web:bob.example",
      headingUpdate("Hello"),
    ),
  );
  await runAlarmNow(stub);
  expect((await docByUri(getDb(env), uri))?.title).toBe("Hello");
});

// bodyText reads a stubbed fetch's body, which the session host sends as
// bytes.
function bodyText(body: unknown): string {
  return typeof body === "string"
    ? body
    : new TextDecoder().decode(body as Uint8Array);
}
