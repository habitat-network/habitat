export * from "./config";
export {
  Credentials,
  DelegationSource,
  type SpaceCredential,
} from "./Credentials";
export * from "./errors";
export {
  Identity,
  publicIdentityResolver,
  type ResolvedIdentity,
} from "./Identity";
export { SpaceClient, type SpaceCallError } from "./SpaceClient";
export { normalizeSpaceUri, parseSpaceRef } from "./wire";
