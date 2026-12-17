import { createMiddleware, createStart } from "@tanstack/react-start";

// serverFnSpan names each server function call's trace after the function
// (src/server/serverFnSpan.ts). It runs before every server function's own
// middleware and handler, so the request's active span is still its root.
// Its imports are dynamic so that nothing server-only reaches the client
// bundle, which keeps only the (empty) client half of a middleware.
const serverFnSpan = createMiddleware({ type: "function" }).server(
  async ({ next, serverFnMeta }) => {
    const [{ tracing }, { getRequest }, { nameServerFnSpan }] =
      await Promise.all([
        import("cloudflare:workers"),
        import("@tanstack/react-start/server"),
        import("@/server/serverFnSpan"),
      ]);
    // Local runtimes (the test pool, `vite dev`) can ship a stub `tracing`
    // without getActiveSpan.
    const root =
      typeof tracing?.getActiveSpan === "function"
        ? tracing.getActiveSpan()
        : undefined;
    nameServerFnSpan(getRequest(), root, serverFnMeta.name);
    return next();
  },
);

export const startInstance = createStart(() => ({
  functionMiddleware: [serverFnSpan],
}));
