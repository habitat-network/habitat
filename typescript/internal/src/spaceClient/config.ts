import type { IdentityResolver } from "@atproto-labs/identity-resolver";
import { Context, Duration, Layer } from "effect";

export interface SpaceClientOptions {
  /**
   * Resolves the DIDs of space authorities and repos. Defaults to the public
   * did:plc / did:web network; pass e.g. a HabitatIdentityResolver to resolve
   * identities the public network doesn't know.
   */
  readonly identityResolver?: IdentityResolver;
  readonly credentialCacheCapacity: number;
  readonly credentialRefreshLead: Duration.Duration;
  readonly requestRetryBase: Duration.Duration;
  readonly requestRetries: number;
  /** Deadline for one request to return its response headers. */
  readonly requestTimeout: Duration.Duration;
}

export const defaultSpaceClientOptions: SpaceClientOptions = {
  credentialCacheCapacity: 1024,
  credentialRefreshLead: Duration.seconds(30),
  requestRetryBase: Duration.millis(500),
  requestRetries: 2,
  requestTimeout: Duration.seconds(30),
};

export const SpaceClientConfig = Context.Reference<SpaceClientOptions>(
  "internal/spaceClient/SpaceClientConfig",
  { defaultValue: () => defaultSpaceClientOptions },
);

export const spaceClientConfigLayer = (
  options: Partial<SpaceClientOptions> = {},
) =>
  Layer.succeed(SpaceClientConfig, {
    ...defaultSpaceClientOptions,
    ...options,
  });
