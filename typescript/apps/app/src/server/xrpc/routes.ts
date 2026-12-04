import type { Service } from "@atproto/lex";
import { Effect } from "effect";
import { AppEnv } from "@/server/effect/services";

// groupHostService is the Atproto-Proxy target for methods the Habitat
// instance serves (network.habitat.*, org.atgrp.*): the instance's own DID,
// from where it is hosted, never a group's.
export const groupHostService: Effect.Effect<Service, never, AppEnv> =
  Effect.gen(function* () {
    const env = yield* AppEnv;
    return `did:web:${new URL(env.APP_HABITAT_URL).host}#atgrp` as Service;
  });
