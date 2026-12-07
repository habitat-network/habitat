import { Duration, Effect, Layer } from "effect";
import { type SpaceClientOptions, spaceClientConfigLayer } from "../config";
import { DelegationSource } from "../Credentials";
import { CredentialError, errorMessage } from "../errors";
import { publicIdentityResolver } from "../Identity";
import { type FakeNetwork, PLC_URL } from "./fakeNetwork";

/** Resolves against the fake PLC directory, with short retry delays. */
export const testConfig = (overrides: Partial<SpaceClientOptions> = {}) =>
  spaceClientConfigLayer({
    identityResolver: publicIdentityResolver(PLC_URL),
    requestRetryBase: Duration.millis(5),
    ...overrides,
  });

/** Delegation tokens from each space authority's own session. */
export const fakeDelegation = (net: FakeNetwork) =>
  Layer.succeed(
    DelegationSource,
    DelegationSource.of({
      issue: (space) =>
        Effect.tryPromise({
          try: () => net.delegationTokenFor(space),
          catch: (error) =>
            new CredentialError({
              space,
              reason: "NoDelegation",
              message: errorMessage(error),
            }),
        }),
    }),
  );
