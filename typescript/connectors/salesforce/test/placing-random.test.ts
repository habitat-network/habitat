// Random histories of placing records. See world.ts.

import { it } from "vitest";

import "./quiet.ts";
import { World } from "./world.ts";

// More of them, to look for something rare: BLOCKS=60 SEEDS=10 npx vitest run test/placing-random
const BLOCKS = Number(process.env.BLOCKS ?? 5);
const SEEDS = Number(process.env.SEEDS ?? 8);
const FIRST = Number(process.env.FIRST ?? 0);
/**
 * Seeds that found something. The first three: a space got readers while a record that had failed
 * was in it. The next two: what `late` excuses, which the second still needs. The sixth: a record
 * that waits though only its space is to blame (isExcused). The last two: one that was left out
 * before the siege.
 */
const FOUND = [50042, 70285, 200160, 100161, 600005, 800046, 171048, 176040];
const STEPS = 25;

it.each(Array.from({ length: BLOCKS }, (_, i) => i))(
  "shows nobody what Salesforce never did, and in the end all it does (block %i)",
  { timeout: 20_000 },
  async (block) => {
    const seeds = Array.from({ length: SEEDS }, (_, i) => FIRST + block * SEEDS + i);
    for (const seed of block === 0 ? [...FOUND, ...seeds] : seeds) {
      const world = new World(seed);
      for (let i = 0; i < STEPS; i++) {
        await world.step(`seed ${seed}, step ${i}`);
      }
      await world.siege(`seed ${seed}`);
      await world.quiet(`seed ${seed}`);
      world.checkAll(`seed ${seed}`);
    }
  },
);
