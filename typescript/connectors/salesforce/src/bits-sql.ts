// Bits in SQL: a set of connections in a column (bits.ts) is tested and changed by the one hex digit
// that holds a slot's bit, so that a statement can do it to a million rows. Past the front of the
// text, substr gives ''.

const HEX = "0123456789abcdef";
const digitOf = (column: string, slot: number) => `substr(${column}, -${(slot >> 2) + 1}, 1)`;
/** Whether the set in the column has the slot. */
export function hasSlot(column: string, slot: number): string {
  const digits = [...HEX].filter((_, n) => n & (1 << (slot & 3))).map((d) => `'${d}'`);
  return `${digitOf(column, slot)} IN (${digits.join(",")})`;
}
/** The set in the column, without the slot. */
export function withoutSlot(column: string, slot: number): string {
  const places = (slot >> 2) + 1;
  const digit = `substr('${HEX}', instr('${HEX}', ${digitOf(column, slot)}) - ${1 << (slot & 3)}, 1)`;
  const front = `substr(${column}, 1, length(${column}) - ${places})`;
  const back = `substr(${column}, length(${column}) - ${places - 2})`;
  return `CASE WHEN ${hasSlot(column, slot)}
    THEN ltrim(${front} || ${digit} || ${back}, '0') ELSE ${column} END`;
}
