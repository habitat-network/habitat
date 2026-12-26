// Test stand-in for AtgrpHosts: every group is hosted at HOST, which is not
// APP_HABITAT_URL.

import { Effect, Layer } from "effect";
import { AtgrpHosts, type GroupServer } from "@/server/xrpc/atgrpHosts";

export const HOST: GroupServer = {
  origin: "https://groups.example",
  service: "did:web:groups.example#atgrp",
};

export const fakeHosts = Layer.succeed(
  AtgrpHosts,
  AtgrpHosts.of({ hostOf: () => Effect.succeed(HOST) }),
);
