import { describe, expect, it } from "vitest";
import { FakePear } from "../src/fake-pear.ts";

const GROUP = "did:plc:group";

describe("FakePear relationspaces", () => {
  it("reads through user and space relations", async () => {
    const pear = new FakePear(GROUP);
    const team = await pear.createClosedSpace("t", "1");
    await pear.setMembers(team, ["did:plc:a", "did:plc:b"]);
    const repo = await pear.createRelationSpace("r", "1");
    await pear.setReadRelations(repo, { users: ["did:plc:c"], spaces: [team] });
    expect(pear.effectiveReaders(repo)).toEqual(["did:plc:a", "did:plc:b", "did:plc:c"]);
    expect(pear.violations).toEqual([]);
  });

  it("flags relations set from the content lane or on a memberspace", async () => {
    const pear = new FakePear(GROUP);
    const team = await pear.createClosedSpace("t", "1");
    const repo = await pear.createRelationSpace("r", "1");
    await pear.forLane("content").setReadRelations(repo, { users: [], spaces: [] });
    await pear.setReadRelations(team, { users: [], spaces: [] });
    await pear.setMembers(repo, []);
    expect(pear.violations).toEqual([
      `[content] setReadRelations on ${repo} from the content lane`,
      `setReadRelations on memberspace ${team}`,
      `setMembers on relationspace ${repo}`,
    ]);
  });
});
