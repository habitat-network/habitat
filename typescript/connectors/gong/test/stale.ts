import type { Did } from "@habitat-network/connector-sdk";
import type { Harness } from "@habitat-network/connector-testkit";

import { NS } from "../src/spaces.ts";
import type { GongStore } from "../src/store.ts";

/**
 * Has the harness record a violation when a record is put in one of Gong's spaces that someone can
 * read who, by the store, should not.
 */
export function watchPuts<B>(h: Harness<B>, store: GongStore): void {
  const pear = h.context("content").pear;
  const put = pear.putRecords;
  pear.putRecords = async (space, records) => {
    const [type, skey] = space.split("/").slice(-2) as [string, string];
    if (type.startsWith(NS) && type !== `${NS}.identities`) {
      const may = new Set(wanted(store, `${type.slice(NS.length + 1)}/${skey}`));
      const others = h.pear.effectiveReaders(space).filter((reader) => !may.has(reader));
      if (others.length > 0) h.violations.push(`put in ${space}, still read by ${others}`);
    }
    return put(space, records);
  };
}

/** Who should read the space by the store, those of its coverage spaces included. */
export function wanted(store: GongStore, key: string): Did[] {
  const row = store.readers(key);
  return row ? [...row.users, ...row.through.flatMap((k) => wanted(store, k))] : [];
}

/** Whether someone who should no longer read a space may still, by the store. */
export const waiting = (store: GongStore) =>
  store.recomputeOwed() || store.staleSpaces().length > 0;
