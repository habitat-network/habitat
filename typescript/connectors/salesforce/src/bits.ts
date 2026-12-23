// Sets of connections. Each connection of a group has a slot (0, 1, 2 …), and
// a set of them is a number with those bits, written in hex: short enough to
// keep with every record, and equal sets are equal strings, so SQL can group
// by them. BigInt, as a group may have more connections than a number has bits.

/** A set of connection slots as lower-case hex without leading zeros; "" is empty. */
export type Bits = string;

const read = (b: Bits): bigint => (b === "" ? 0n : BigInt(`0x${b}`));
const write = (n: bigint): Bits => (n === 0n ? "" : n.toString(16));
const bit = (slot: number): bigint => 1n << BigInt(slot);

export const bits = {
  of: (slots: number[]): Bits => write(slots.reduce((n, s) => n | bit(s), 0n)),
  slots(b: Bits): number[] {
    const out: number[] = [];
    for (let n = read(b), slot = 0; n > 0n; n >>= 1n, slot++) if (n & 1n) out.push(slot);
    return out;
  },
  has: (b: Bits, slot: number): boolean => (read(b) & bit(slot)) !== 0n,
  add: (b: Bits, slot: number): Bits => write(read(b) | bit(slot)),
  drop: (b: Bits, slot: number): Bits => write(read(b) & ~bit(slot)),
  and: (a: Bits, b: Bits): Bits => write(read(a) & read(b)),
  or: (a: Bits, b: Bits): Bits => write(read(a) | read(b)),
};
