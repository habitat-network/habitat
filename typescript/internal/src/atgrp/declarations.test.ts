/// <reference types="node" />
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { PERMISSION_SETS, SPACE_COLLECTIONS } from "./declarations";

const dir = join(__dirname, "../../../../lexicons/org/atgrp");

describe("declarations", () => {
  it("match the lexicons pear embeds", () => {
    const sets: Record<string, unknown> = {};
    const collections: Record<string, unknown> = {};
    const files = readdirSync(dir).filter(
      (f: string) =>
        f.startsWith("auth") ||
        ["meta.json", "members.json", "inbox.json"].includes(f),
    );
    for (const f of files) {
      const doc = JSON.parse(readFileSync(join(dir, f), "utf8"));
      const main = doc.defs.main;
      if (main.type === "permission-set") {
        sets[doc.id] = main.permissions.map(
          ({ type: _type, ...rest }: Record<string, unknown>) => rest,
        );
      } else {
        collections[doc.id] = main.collections;
      }
    }
    expect(PERMISSION_SETS).toEqual(sets);
    expect(SPACE_COLLECTIONS).toEqual(collections);
  });
});
