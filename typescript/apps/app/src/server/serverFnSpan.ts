import { AsyncLocalStorage } from "node:async_hooks";
import { tracing } from "cloudflare:workers";

// Names a server function call's trace after the function, not its URL.
//
// Workers names an invocation's root span after the request, and every
// server function is answered at /_serverFn/<id>, where the id is a hash
// that Workers Observability redacts as ID-shaped. So every call showed up as
// `GET https://app.habitat.network/_serverFn/REDACTED`, and telling calls
// apart meant opening each trace. The function's own name is already known
// to runEffect (it names the function's Effect span), so the root span takes
// that name once runEffect starts: `GET /_serverFn/mcp.list`.
//
// The entry (./entry.ts) holds the root span for the request in
// serverFnRoot while a server function request runs. Only those requests
// rename it: during SSR a loader calls server functions directly, in the
// page's own request, whose root span keeps the page's URL. The first
// runEffect in the request names it; a nested one leaves it alone.

interface ServerFnRoot {
  readonly span: Span;
  readonly method: string;
  named: boolean;
}

const serverFnRoot = new AsyncLocalStorage<ServerFnRoot>();

// SERVER_FN_PREFIX is TanStack Start's default serverFns.base.
const SERVER_FN_PREFIX = "/_serverFn/";

// withServerFnRoot runs handle with request's root span held for
// nameServerFnSpan, when request calls a server function. Local runtimes
// (the test pool, `vite dev`) can ship a stub `tracing` without
// getActiveSpan; they run handle as is.
export function withServerFnRoot<T>(
  request: Request,
  url: URL,
  handle: () => T,
): T {
  if (!url.pathname.startsWith(SERVER_FN_PREFIX)) return handle();
  const span =
    typeof tracing?.getActiveSpan === "function"
      ? tracing.getActiveSpan()
      : undefined;
  if (!span) return handle();
  return serverFnRoot.run(
    { span, method: request.method, named: false },
    handle,
  );
}

// nameServerFnSpan names the server function request's root span after
// name, the function's span name. It does nothing outside a server function
// request, or once the request's root span is named.
export function nameServerFnSpan(name: string) {
  const root = serverFnRoot.getStore();
  if (!root || root.named) return;
  root.named = true;
  root.span
    .updateName(`${root.method} ${SERVER_FN_PREFIX}${name}`)
    .setAttribute("server_fn.name", name);
}
