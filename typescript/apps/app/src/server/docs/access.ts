// Access is one kind of access to a space, in the vocabulary of space scopes
// that network.habitat.relationship records and methods use. Nothing is
// implied: a relation lists every kind it grants.
export type Access =
  "read" | "create" | "update" | "delete" | "manage:update" | "manage:delete";

// The access lists chalk grants: reading, writing (which reads too),
// managing (which writes too, and lets the holder share), and owning.
export const READ: Access[] = ["read"];
export const WRITE: Access[] = ["read", "create", "update", "delete"];
export const MANAGE: Access[] = [...WRITE, "manage:update"];
export const OWN: Access[] = [...MANAGE, "manage:delete"];

// holds names the single access that marks each level, for checks and for a
// spaceRelation's subjectAccess: whoever holds it holds that level, since
// only it and the levels above grant it.
export const holds = {
  read: "read",
  write: "create",
  manage: "manage:update",
  own: "manage:delete",
} as const satisfies Record<string, Access>;

// accessList reads a relation's access list off a record or view value, or
// undefined when it isn't a list of strings.
export function accessList(value: unknown): string[] | undefined {
  if (!Array.isArray(value)) return undefined;
  if (!value.every((a): a is string => typeof a === "string")) return undefined;
  return value;
}

// writesWithoutManaging reports whether access is a writer's and no more:
// what a commenter grant is, as opposed to the owner or a manager, who
// write too.
export function writesWithoutManaging(access: readonly string[]): boolean {
  return access.includes(holds.write) && !access.includes(holds.manage);
}
