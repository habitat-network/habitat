import { isValidDid, isValidNsid, isValidRecordKey } from "@atproto/syntax";
import {
  PERMISSION_SETS,
  SPACE_COLLECTIONS,
  type LexPermission,
} from "./declarations";

// The group permission algebra, ported from pear's internal/atgrp
// (permissions.go) so apps can tell what a member's roles allow and hide the
// controls they can't use. pear checks every write again on its own.

const WILDCARD = "*";
const RECORD_ACTIONS = ["read", "create", "update", "delete"];

export type WriteAction = "create" | "update" | "delete";
export type RecordAction = "read" | "read_self" | WriteAction;

// A space a permission is checked against.
export interface SpaceSelector {
  type: string;
  authority: string;
  key: string;
}

interface Permission {
  resource: "space" | "rpc";
  // Space type, or RPC method.
  primary: string;
  // Space authority, or RPC audience.
  secondary: string;
  key: string;
  collection: string;
  operation: string;
}

function isWriteAction(action: string): action is WriteAction {
  return action === "create" || action === "update" || action === "delete";
}

function selectorCovers(held: string, want: string): boolean {
  return held === want || held === WILDCARD;
}

function covers(p: Permission, want: Permission): boolean {
  if (
    p.resource !== want.resource ||
    !selectorCovers(p.primary, want.primary) ||
    !selectorCovers(p.secondary, want.secondary) ||
    !selectorCovers(p.key, want.key) ||
    !selectorCovers(p.collection, want.collection)
  ) {
    return false;
  }
  return (
    p.operation === want.operation ||
    (p.operation === "read" && want.operation === "read_self")
  );
}

function parseSpacePermission(
  group: string,
  scope: LexPermission,
): Permission[] {
  const base = {
    resource: "space" as const,
    primary: scope.spaceType ?? "",
    secondary: scope.authority ?? "",
    key: scope.skey ?? "",
    collection: "",
  };
  if (base.primary !== WILDCARD && !isValidNsid(base.primary)) {
    throw new Error(`invalid space type ${base.primary}`);
  }
  if (base.secondary === "" || base.secondary === "self") {
    base.secondary = group;
  } else if (base.secondary !== WILDCARD && !isValidDid(base.secondary)) {
    throw new Error(`invalid authority ${base.secondary}`);
  }
  if (base.key === "") {
    base.key = WILDCARD;
  } else if (base.key !== WILDCARD && !isValidRecordKey(base.key)) {
    throw new Error(`invalid space key ${base.key}`);
  }
  const collections =
    scope.collection && scope.collection.length > 0
      ? scope.collection
      : (SPACE_COLLECTIONS[base.primary] ?? []);
  for (const c of collections) {
    if (c !== WILDCARD && !isValidNsid(c)) {
      throw new Error(`invalid collection ${c}`);
    }
  }
  const grants: Permission[] = [];
  const actions =
    scope.action && scope.action.length > 0 ? scope.action : RECORD_ACTIONS;
  for (const action of actions) {
    if (action === "read" || action === "read_self") {
      grants.push({ ...base, operation: action });
    } else if (isWriteAction(action)) {
      for (const collection of collections) {
        grants.push({ ...base, collection, operation: action });
      }
    } else {
      throw new Error(`invalid record action ${action}`);
    }
  }
  for (const manage of scope.manage ?? []) {
    if (!isWriteAction(manage)) {
      throw new Error(`invalid space management action ${manage}`);
    }
    grants.push({ ...base, operation: `manage:${manage}` });
  }
  return grants;
}

function parseRpc(method: string, audience: string): Permission {
  if (method !== WILDCARD && !isValidNsid(method)) {
    throw new Error(`invalid method ${method}`);
  }
  if (audience !== WILDCARD) {
    const [did, fragment, extra] = audience.split("#");
    if (!isValidDid(did ?? "") || !fragment || extra !== undefined) {
      throw new Error("RPC audience must identify a service");
    }
  } else if (method === WILDCARD) {
    throw new Error("unbounded RPC permission");
  }
  return {
    resource: "rpc",
    primary: method,
    secondary: audience,
    key: "",
    collection: "",
    operation: "",
  };
}

// validParams mirrors pear: single-valued keys appear once, every key is
// known, and no value is empty.
function validParams(
  params: URLSearchParams,
  single: string[],
  multiple: string[],
): boolean {
  for (const key of new Set(params.keys())) {
    const values = params.getAll(key);
    const ok =
      (single.includes(key) && values.length === 1) || multiple.includes(key);
    if (!ok || values.includes("")) return false;
  }
  return true;
}

function parseScope(group: string, scope: string): Permission[] {
  if (scope === "" || scope.length > 2000 || /\s/.test(scope)) {
    throw new Error("invalid permission length or whitespace");
  }
  const q = scope.indexOf("?");
  const head = q < 0 ? scope : scope.slice(0, q);
  const params = new URLSearchParams(q < 0 ? "" : scope.slice(q + 1));
  const colon = head.indexOf(":");
  const kind = colon < 0 ? head : head.slice(0, colon);
  const name = decodeURIComponent(colon < 0 ? "" : head.slice(colon + 1));
  switch (kind) {
    case "include": {
      const set = PERMISSION_SETS[name];
      if (!set || !validParams(params, [], [])) {
        throw new Error(`unsupported permission set ${name}`);
      }
      return set.flatMap((entry) => {
        if (entry.resource === "space") {
          return parseSpacePermission(group, entry);
        }
        if (entry.resource === "rpc") {
          return (entry.lxm ?? []).map((m) => parseRpc(m, entry.aud ?? ""));
        }
        throw new Error(
          `unsupported permission set resource ${entry.resource}`,
        );
      });
    }
    case "space":
      if (
        !validParams(
          params,
          ["authority", "skey"],
          ["collection", "action", "manage"],
        )
      ) {
        throw new Error("invalid space selectors");
      }
      return parseSpacePermission(group, {
        resource: "space",
        spaceType: name,
        authority: params.get("authority") ?? undefined,
        skey: params.get("skey") ?? undefined,
        collection: params.getAll("collection"),
        action: params.getAll("action"),
        manage: params.getAll("manage"),
      });
    case "rpc": {
      if (!validParams(params, ["aud"], ["lxm"])) {
        throw new Error("invalid RPC selectors");
      }
      let methods = params.getAll("lxm");
      if (name !== "") {
        if (methods.length > 0) {
          throw new Error(
            "RPC method uses both positional and query selectors",
          );
        }
        methods = [name];
      }
      if (methods.length === 0) throw new Error("missing RPC method");
      return methods.map((m) => parseRpc(m, params.get("aud") ?? ""));
    }
    default:
      throw new Error(`unsupported permission resource ${kind}`);
  }
}

// PermissionSet is the union of the group-wide grants a member's roles
// carry, as written in org.atgrp.role permissions.
export class PermissionSet {
  private constructor(
    private readonly grants: Permission[],
    private readonly all: boolean,
  ) {}

  // parse expands role permissions for group. Invalid entries grant
  // nothing, as in pear.
  static parse(group: string, scopes: readonly string[]): PermissionSet {
    const grants: Permission[] = [];
    for (const scope of scopes) {
      try {
        grants.push(...parseScope(group, scope));
      } catch {
        // An invalid permission grants nothing.
      }
    }
    return new PermissionSet(grants, false);
  }

  // everything is what the group account itself holds.
  static everything(): PermissionSet {
    return new PermissionSet([], true);
  }

  private allows(want: Permission): boolean {
    return this.all || this.grants.some((held) => covers(held, want));
  }

  // allowsRecord checks one record operation in space. Reads ignore the
  // collection, and read includes read_self.
  allowsRecord(
    space: SpaceSelector,
    collection: string,
    action: RecordAction,
  ): boolean {
    const want: Permission = {
      resource: "space",
      primary: space.type,
      secondary: space.authority,
      key: space.key,
      collection: "",
      operation: action,
    };
    if (action !== "read" && action !== "read_self") {
      if (collection === "" || collection === WILDCARD) return false;
      want.collection = collection;
    }
    return this.allows(want);
  }

  // allowsManage checks an operation on the space itself: creating,
  // updating (its policy) or deleting it.
  allowsManage(space: SpaceSelector, action: WriteAction): boolean {
    return this.allows({
      resource: "space",
      primary: space.type,
      secondary: space.authority,
      key: space.key,
      collection: "",
      operation: `manage:${action}`,
    });
  }

  // allowsScope reports whether this set already covers everything scope, a
  // role permission written for group, grants: what pear asks before letting
  // a member add it to a role. A scope that doesn't parse is never covered.
  allowsScope(group: string, scope: string): boolean {
    let wanted: Permission[];
    try {
      wanted = parseScope(group, scope);
    } catch {
      return false;
    }
    return wanted.every((want) => this.allows(want));
  }

  // allowsRpc checks a call to method at audience (a service DID with its
  // fragment).
  allowsRpc(method: string, audience: string): boolean {
    return this.allows({
      resource: "rpc",
      primary: method,
      secondary: audience,
      key: "",
      collection: "",
      operation: "",
    });
  }
}

// permissionError is why scope can't be a role permission, or null when it
// parses. pear ignores a permission it can't parse, so a role editor should
// refuse one before saving it.
export function permissionError(scope: string): string | null {
  try {
    parseScope("did:web:group.invalid", scope);
    return null;
  } catch (e) {
    return e instanceof Error ? e.message : String(e);
  }
}
